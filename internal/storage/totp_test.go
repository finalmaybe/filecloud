package storage

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"testing"
	"time"
)

func TestClearAccountTOTPIsAtomicWithStepConsumptionAndRevocation(t *testing.T) {
	store := openAccountStore(t)
	defer closeAccountStore(t, store)
	ctx := t.Context()
	now := time.Now().UTC()
	step := now.Unix() / 30
	actor := User{ID: "actor", Username: "actor", PasswordHash: "fixture-hash"}
	target := User{ID: "target", Username: "target", PasswordHash: "fixture-hash"}
	var actorKey, targetKey [20]byte
	rand.Read(actorKey[:])
	rand.Read(targetKey[:])
	for _, tc := range []struct {
		user User
		key  []byte
	}{{actor, actorKey[:]}, {target, targetKey[:]}} {
		if err := store.CreateUser(ctx, tc.user, now); err != nil {
			t.Fatal("could not create account fixture")
		}
		if err := store.PrepareTOTP(ctx, tc.user, tc.key, now.Add(time.Minute)); err != nil {
			t.Fatal("could not prepare fixture factor")
		}
		if err := store.EnableTOTP(ctx, tc.user, tc.key, step-1, now); err != nil {
			t.Fatal("could not enable fixture factor")
		}
	}
	// Populate every recovery field, including an abandoned pending value.
	if _, err := store.DB().ExecContext(ctx, `UPDATE users SET totp_pending = ?, totp_pending_until = ?,
		totp_attempt_start = ?, totp_attempt_count = 4 WHERE id = ?`, targetKey[:], now.Add(time.Minute).Unix(), now.Unix(), target.ID); err != nil {
		t.Fatal("could not populate target TOTP state")
	}
	actorSession, revokedActorSession, targetSession := [sha256.Size]byte{1}, [sha256.Size]byte{2}, [sha256.Size]byte{3}
	for _, tc := range []struct {
		id    string
		token [sha256.Size]byte
	}{{actor.ID, actorSession}, {actor.ID, revokedActorSession}, {target.ID, targetSession}} {
		if err := store.CreateSession(ctx, tc.id, tc.token, "fixture", now, now.Add(time.Hour)); err != nil {
			t.Fatal("could not create session fixture")
		}
	}
	if revoked, err := store.RevokeSession(ctx, revokedActorSession, now); err != nil || !revoked {
		t.Fatal("could not revoke actor session fixture")
	}
	if err := store.ClearAccountTOTP(ctx, actor, revokedActorSession, actorKey[:], step, target.ID, now); !errors.Is(err, ErrTOTPState) {
		t.Fatal("a revoked administrator session could authorize recovery")
	}
	if err := store.ClearAccountTOTP(ctx, actor, actorSession, nil, -1, target.ID, now); !errors.Is(err, ErrTOTPState) {
		t.Fatal("a stale password-only check could authorize recovery after enabling TOTP")
	}

	clearTarget := func() error {
		return store.ClearAccountTOTP(ctx, actor, actorSession, actorKey[:], step, target.ID, now)
	}
	if _, err := store.DB().ExecContext(ctx, `CREATE TRIGGER fail_totp_revocation BEFORE UPDATE OF revoked_at
		ON access_tokens BEGIN SELECT RAISE(ABORT, 'test session revocation failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := clearTarget(); err == nil {
		t.Fatal("expected session revocation to fail")
	}
	if enabled, pending, err := store.TOTPStatus(ctx, target.ID, now); err != nil || !enabled || !pending {
		t.Fatal("failed session revocation changed target TOTP state")
	}
	if id, err := store.FindActiveSession(ctx, targetSession, now); err != nil || id != target.ID {
		t.Fatal("failed session revocation changed the target session")
	}
	if _, err := store.DB().ExecContext(ctx, `DROP TRIGGER fail_totp_revocation`); err != nil {
		t.Fatal(err)
	}
	if err := clearTarget(); err != nil {
		t.Fatal("recovery failed or the failed transaction consumed the administrator’s step")
	}
	var fullyCleared bool
	if err := store.DB().QueryRowContext(ctx, `SELECT totp_secret IS NULL AND totp_last_step = -1 AND totp_pending IS NULL
		AND totp_pending_until = 0 AND totp_attempt_start = 0 AND totp_attempt_count = 0 FROM users WHERE id = ?`, target.ID).Scan(&fullyCleared); err != nil || !fullyCleared {
		t.Fatal("recovery did not reset every target TOTP field")
	}
	if _, err := store.FindActiveSession(ctx, targetSession, now); !errors.Is(err, ErrSessionNotFound) {
		t.Fatal("recovery did not revoke the target session")
	}
	if id, err := store.FindActiveSession(ctx, actorSession, now); err != nil || id != actor.ID {
		t.Fatal("recovery revoked the administrator’s session")
	}
}
