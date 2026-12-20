package storage

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"testing"
	"time"
)

// Whether login wins the race or loses it, an old password cannot leave a live session.
func TestVerifiedLoginDuringPasswordChange(t *testing.T) {
	s := openAccountStore(t)
	defer closeAccountStore(t, s)
	ctx, now := t.Context(), time.Now().UTC()
	user := User{ID: "owner", Username: "Á\x00lice", PasswordHash: "v0"}
	if err := s.CreateUser(ctx, user, now); err != nil {
		t.Fatal(err)
	}
	if found, err := s.FindUserByUsername(ctx, "a\u0301\x00lice"); err != nil || found != user {
		t.Fatalf("read canonical username with embedded NUL: %+v, %v", found, err)
	}
	lib, _, err := s.CreateLibrary(ctx, Library{ID: "lib", OwnerUserID: user.ID, Name: "docs\x00Home"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if found, err := s.GetLibrary(ctx, user.ID, lib.ID); err != nil || found.Name != lib.Name {
		t.Fatalf("library name: %q, %v", found.Name, err)
	}
	for i := 1; i <= 8; i++ {
		token := sha256.Sum256([]byte(fmt.Sprint(i)))
		next := fmt.Sprintf("v%d", i)
		start := make(chan struct{})
		result := make(chan error, 1)
		go func(current User) {
			<-start
			result <- s.CreateVerifiedSession(ctx, current, token, "device\x00tag", "CLI", now, now.Add(time.Hour))
		}(user)
		close(start)
		changed := s.ChangePassword(ctx, user, next, now)
		login := <-result
		if changed != nil || (login != nil && !errors.Is(login, ErrSessionNotFound)) {
			t.Fatalf("change password: %v; login: %v", changed, login)
		}
		if _, err := s.FindActiveSession(ctx, token, now); !errors.Is(err, ErrSessionNotFound) {
			t.Fatalf("session from stale password: %v", err)
		}
		user.PasswordHash = next
	}
}
