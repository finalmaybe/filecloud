package auth

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/mingming-cn/filecloud/internal/storage"
)

func TestStagedAPILogin(t *testing.T) {
	raw, store, now := newTestHandler(t, nil, nil)
	defer closeTestStore(t, store)
	sessions := raw.(*Sessions)
	sessions.core.config.Now = func() time.Time { return now }
	sessions.core.config.Random = rand.Reader
	const path = "/v1/sessions"
	type result struct {
		RetCode      int
		PendingLogin string
		Session      *Session
	}
	check := func(w *httptest.ResponseRecorder, status, code int) result {
		t.Helper()
		var r result
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &r) != nil || r.RetCode != code {
			t.Fatalf("login response: got status %d code %d, want status %d code %d", w.Code, r.RetCode, status, code)
		}
		if status == http.StatusUnauthorized && w.Header().Get("WWW-Authenticate") != "Bearer" {
			t.Fatal("missing authentication response header")
		}
		if status != http.StatusOK && r.Session != nil || status != http.StatusAccepted && r.PendingLogin != "" {
			t.Fatal("unexpected credential in login response")
		}
		return r
	}
	start := func(username, password string) *httptest.ResponseRecorder {
		t.Helper()
		data, err := json.Marshal(createSessionRequest{Username: username, Password: password, DeviceName: "Desktop"})
		if err != nil {
			t.Fatal(err)
		}
		return requestWithHeaders(sessions, http.MethodPost, path, string(data), "", "192.0.2.1:1234", map[string]string{
			"Content-Type": "application/json", LoginFlowHeader: LoginFlowTwoStep,
		})
	}
	complete := func(ticket, code string) *httptest.ResponseRecorder {
		t.Helper()
		data, err := json.Marshal(struct{ PendingLogin, TOTPCode string }{ticket, code})
		if err != nil {
			t.Fatal(err)
		}
		return request(sessions, http.MethodPost, path+"/totp", string(data), "")
	}
	const password = "correct password"
	if r := check(start("Alice", password), http.StatusOK, 0); r.Session == nil || r.Session.AccessToken == "" {
		t.Fatal("password-only account did not get an API session")
	}
	secret := enableLoginTOTP(t, store, now)
	wrongPassword, unknownUser := start("Alice", "wrong-password"), start("not-a-user", "wrong-password")
	check(wrongPassword, http.StatusUnauthorized, 1001)
	check(unknownUser, http.StatusUnauthorized, 1001)
	if wrongPassword.Body.String() != unknownUser.Body.String() {
		t.Fatal("credential errors were not uniform")
	}
	code := totpCode(secret, now.Unix()/_totpPeriodSeconds)
	check(complete("", code), http.StatusUnauthorized, SessionPendingCode)
	forged := pendingLoginPrefix + "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	check(complete(forged, code), http.StatusUnauthorized, SessionPendingCode)
	ticket := check(start("Alice", password), http.StatusAccepted, 0).PendingLogin
	if !validPendingLogin(ticket) {
		t.Fatal("missing pending credential")
	}
	if _, err := activeSession(t.Context(), store, now, "", ticket); !errors.Is(err, storage.ErrSessionNotFound) {
		t.Fatal("pending credential authenticated as a bearer token")
	}
	if _, err := sessions.CompleteBrowserLogin(t.Context(), ticket, code); !errors.Is(err, ErrPendingLogin) {
		t.Fatal("API pending credential was usable as a browser credential")
	}
	_, browserTicket, err := sessions.StartBrowserLogin(t.Context(), "Alice", password, "test")
	if err != nil || browserTicket == "" {
		t.Fatal("no pending browser credential")
	}
	check(complete(browserTicket, code), http.StatusUnauthorized, SessionPendingCode)
	check(complete(ticket, ""), http.StatusUnauthorized, SessionTOTPCode)
	check(complete(ticket, "invalid"), http.StatusUnauthorized, SessionTOTPCode)
	session := check(complete(ticket, code), http.StatusOK, 0).Session
	if session == nil || session.UserID != "user-id" || session.AccessToken == "" {
		t.Fatal("valid code did not issue a bearer session")
	}
	if _, err := activeSession(t.Context(), store, now, "", session.AccessToken); err != nil {
		t.Fatal("verified bearer session was not active")
	}
	check(complete(ticket, totpCode(secret, now.Unix()/_totpPeriodSeconds+1)), http.StatusUnauthorized, SessionPendingCode)
	ticket = check(start("Alice", password), http.StatusAccepted, 0).PendingLogin
	check(complete(ticket, code), http.StatusUnauthorized, SessionTOTPCode)
	now = now.Add(PendingLoginLifetime)
	check(complete(ticket, totpCode(secret, now.Unix()/_totpPeriodSeconds)), http.StatusUnauthorized, SessionPendingCode)
}

func enableLoginTOTP(t *testing.T, store *storage.Store, now time.Time) []byte {
	t.Helper()
	user, err := store.FindUserByUsername(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	secret := []byte("12345678901234567890")
	if err := store.PrepareTOTP(t.Context(), user, secret, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := store.EnableTOTP(t.Context(), user, secret, now.Unix()/_totpPeriodSeconds-1, now); err != nil {
		t.Fatal(err)
	}
	return secret
}

func TestCompleteBrowserLoginRechecksAccount(t *testing.T) {
	for _, change := range []string{"password reset", "TOTP cleared", "TOTP replaced"} {
		t.Run(change, func(t *testing.T) {
			raw, store, now := newTestHandler(t, nil, nil)
			defer closeTestStore(t, store)
			sessions := raw.(*Sessions)
			secret := enableLoginTOTP(t, store, now)
			_, pending, err := sessions.StartBrowserLogin(t.Context(), "alice", "correct password", "test")
			if err != nil || pending == "" {
				t.Fatal("no pending browser credential")
			}
			if change == "password reset" {
				hash, err := HashPassword([]byte("new password"), sessions.core.config.Params, nil)
				if err != nil {
					t.Fatal(err)
				}
				if err := store.ResetPassword(t.Context(), "alice", hash, now); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := store.ResetTOTP(t.Context(), "alice", now); err != nil {
					t.Fatal(err)
				}
				if change == "TOTP replaced" {
					user, err := store.FindUserByUsername(t.Context(), "alice")
					if err != nil {
						t.Fatal(err)
					}
					secret = []byte("98765432109876543210")
					if err := store.PrepareTOTP(t.Context(), user, secret, now.Add(time.Minute)); err != nil {
						t.Fatal(err)
					}
					if err := store.EnableTOTP(t.Context(), user, secret, now.Unix()/_totpPeriodSeconds-1, now); err != nil {
						t.Fatal(err)
					}
				}
			}
			if session, err := sessions.CompleteBrowserLogin(t.Context(), pending, totpCode(secret, now.Unix()/_totpPeriodSeconds)); !errors.Is(err, ErrPendingLogin) || session.AccessToken != "" {
				t.Fatal("changed credentials did not require a fresh password step")
			}
		})
	}
}

func TestCompleteBrowserLoginConsumesTicketOnce(t *testing.T) {
	raw, store, now := newTestHandler(t, nil, nil)
	defer closeTestStore(t, store)
	sessions := raw.(*Sessions)
	secret := enableLoginTOTP(t, store, now)
	_, pending, err := sessions.StartBrowserLogin(t.Context(), "alice", "correct password", "test")
	if err != nil || pending == "" {
		t.Fatal("no pending browser credential")
	}
	var group sync.WaitGroup
	results := make(chan error, 2)
	for delta := range int64(2) {
		group.Go(func() {
			_, err := sessions.CompleteBrowserLogin(t.Context(), pending, totpCode(secret, now.Unix()/_totpPeriodSeconds+delta))
			results <- err
		})
	}
	group.Wait()
	close(results)
	issued := 0
	for err := range results {
		if err == nil {
			issued++
		} else if !errors.Is(err, ErrKDFBusy) && !errors.Is(err, ErrPendingLogin) {
			t.Fatal(err)
		}
	}
	if issued != 1 {
		t.Fatalf("one ticket issued %d sessions", issued)
	}
}

func TestPendingLoginPerAccountLimit(t *testing.T) {
	h := &handler{config: HandlerConfig{Random: rand.Reader}}
	user := storage.User{ID: "one-account"}
	secret := []byte("12345678901234567890")
	now := time.Now()
	var first string
	for i := range maxPendingLoginsPerUser + 1 {
		ticket, err := h.beginPendingLogin(user, secret, "device", "", now.Add(time.Duration(i)*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = ticket
		}
	}
	if len(h.pendingLogins.entries) != maxPendingLoginsPerUser || h.pendingLogins.lookup(pendingLoginKey("", first), now) != nil {
		t.Fatal("an account was not limited to its most recent pending logins")
	}
}
