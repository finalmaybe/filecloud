package auth

import (
	"encoding/base32"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/mingming-cn/filecloud/internal/storage"
)

func TestTOTPCodeRFC6238SHA1SixDigits(t *testing.T) {
	// RFC 6238 Appendix B publishes 8-digit vectors. Six digits are their last six digits.
	secret := []byte("12345678901234567890")
	for _, vector := range []struct {
		unix int64
		code string
	}{
		{59, "287082"}, {1111111109, "081804"}, {1111111111, "050471"},
		{1234567890, "005924"}, {2000000000, "279037"}, {20000000000, "353130"},
	} {
		if totpCode(secret, vector.unix/30) != vector.code {
			t.Errorf("RFC vector mismatch at Unix second %d", vector.unix)
		}
	}
	const step = 41152263
	for _, delta := range []int64{-2, -1, 0, 1, 2} {
		got, err := totpStep(secret, totpCode(secret, step+delta), time.Unix(step*30+29, 0))
		valid := -1 <= delta && delta <= 1
		if valid && (err != nil || got != step+delta) || !valid && !errors.Is(err, ErrTOTPCode) {
			t.Errorf("unexpected result for time-step offset %d", delta)
		}
	}
}

func TestTOTPSetupExpiryAndAttemptLimit(t *testing.T) {
	raw, store, now := newTestHandler(t, nil, nil)
	defer closeTestStore(t, store)
	sessions := raw.(*Sessions)
	sessions.core.config.Now = func() time.Time { return now }
	const id, password, remote = "user-id", "correct password", "test-source"
	prepare := func() []byte {
		t.Helper()
		key, err := sessions.PrepareTOTP(t.Context(), id, password, remote)
		if err != nil {
			t.Fatal("could not prepare TOTP")
		}
		secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(key)
		if err != nil || len(secret) != 20 {
			t.Fatal("setup did not yield a 160-bit Base32 key")
		}
		return secret
	}
	secret := prepare()
	now = now.Add(_totpSetupLifetime)
	if err := sessions.ChangeTOTP(t.Context(), id, password, totpCode(secret, now.Unix()/30), remote, true); !errors.Is(err, storage.ErrTOTPState) {
		t.Fatal("expired setup was not rejected")
	}
	secret = prepare()
	for range 5 {
		if err := sessions.ChangeTOTP(t.Context(), id, password, "invalid", remote, true); !errors.Is(err, ErrTOTPCode) {
			t.Fatal("wrong code was not rejected")
		}
	}
	secret = prepare() // Replacing a pending key must not reset the verification budget.
	if err := sessions.ChangeTOTP(t.Context(), id, password, totpCode(secret, now.Unix()/30), remote, true); !errors.Is(err, storage.ErrTOTPLimit) {
		t.Fatal("sixth setup attempt should be throttled")
	}
	now = now.Add(storage.TOTPAttemptWindow)
	if err := sessions.ChangeTOTP(t.Context(), id, password, totpCode(secret, now.Unix()/30), remote, true); err != nil {
		t.Fatal("valid setup confirmation should work after throttling expires")
	}
	session, pending, err := sessions.StartBrowserLogin(t.Context(), "alice", password, remote)
	if err != nil || pending == "" || session.AccessToken != "" {
		t.Fatal("browser sign-in did not request verification")
	}
	for range 5 {
		if _, err := sessions.CompleteBrowserLogin(t.Context(), pending, "invalid"); !errors.Is(err, ErrTOTPCode) {
			t.Fatal("wrong login code was not rejected")
		}
	}
	body, _ := json.Marshal(createSessionRequest{Username: "ALICE", Password: password, DeviceName: "CLI", TOTPCode: "invalid"})
	w := request(sessions, http.MethodPost, "/v1/sessions", string(body), "")
	var reply struct{ RetCode int }
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "300" || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.RetCode != SessionTOTPLimitedCode {
		t.Fatal("browser attempt budget was not applied to API sign-in")
	}
}

func TestTOTPConcurrentSessionConsumesStepOnce(t *testing.T) {
	_, store, now := newTestHandler(t, nil, nil)
	defer closeTestStore(t, store)
	user, err := store.FindUserByUsername(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	secret := []byte("12345678901234567890")
	if err := store.PrepareTOTP(t.Context(), user, secret, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	step := now.Unix() / 30
	if err := store.EnableTOTP(t.Context(), user, secret, step-1, now); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateVerifiedSession(t.Context(), user, [32]byte{3}, "stale password-only login", "CLI", now, now.Add(time.Hour)); !errors.Is(err, storage.ErrSessionNotFound) {
		t.Fatal("password-only session was issued after concurrent enable")
	}
	var group sync.WaitGroup
	results := make(chan error, 2)
	for i := range 2 {
		group.Go(func() {
			results <- store.CreateVerifiedTOTPSession(t.Context(), user, secret, step, [32]byte{byte(i)}, "device", "CLI", now, now.Add(time.Hour))
		})
	}
	group.Wait()
	close(results)
	var accepted, rejected int
	for err := range results {
		switch {
		case err == nil:
			accepted++
		case errors.Is(err, storage.ErrTOTPState):
			rejected++
		default:
			t.Fatal("unexpected storage error when consuming the same time step concurrently")
		}
	}
	if accepted != 1 || rejected != 1 {
		t.Fatalf("concurrent attempts accepted = %d, rejected = %d; want one each", accepted, rejected)
	}
	var count int
	if err := store.DB().QueryRow(`SELECT count(*) FROM access_tokens`).Scan(&count); err != nil || count != 1 {
		t.Fatal("expected exactly one persisted session")
	}
	duplicate := [32]byte{4}
	if err := store.CreateSession(t.Context(), user.ID, duplicate, "test", now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateVerifiedTOTPSession(t.Context(), user, secret, step+1, duplicate, "device", "CLI", now, now.Add(time.Hour)); err == nil {
		t.Fatal("expected the duplicate token hash to fail")
	}
	if err := store.CreateVerifiedTOTPSession(t.Context(), user, secret, step+1, [32]byte{5}, "device", "CLI", now, now.Add(time.Hour)); err != nil {
		t.Fatal("failure to persist a token should not consume its time step")
	}
}
