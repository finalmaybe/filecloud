package storage

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"image"
	"image/png"
	"path/filepath"
	"testing"
	"time"
)

func TestWebProfileMigrationAndPersistence(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), _databaseName)
	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB(t, db)
	s := &Store{db: db}
	migrations := metadataMigrations()
	if err := migrate(ctx, db, migrations[:12]); err != nil {
		t.Fatal(err)
	}
	user := User{ID: "legacy-id", Username: "legacy", PasswordHash: "hash"}
	now := time.Now()
	if err := s.CreateUser(ctx, user, now); err != nil {
		t.Fatal(err)
	}
	if err := s.SetWebLanguagePreference(ctx, user.ID, WebLanguageEnglish); err != nil {
		t.Fatal(err)
	}
	token := sha256.Sum256([]byte("legacy-session"))
	if err := s.CreateSession(ctx, user.ID, token, "Web", now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, db, migrations); err != nil {
		t.Fatal(err)
	}
	if got, err := s.WebProfile(ctx, user.ID); err != nil || got != (WebProfile{Username: "legacy", Language: WebLanguageEnglish}) {
		t.Fatalf("upgraded profile = %+v, %v", got, err)
	}
	if got, err := s.WebAvatar(ctx, user.ID); err != nil || got != nil {
		t.Fatalf("upgraded avatar = %d bytes, %v; want none", len(got), err)
	}
	var avatar bytes.Buffer
	if err := png.Encode(&avatar, image.NewNRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	if err := s.SetWebAvatar(ctx, user.ID, avatar.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := s.RenameUser(ctx, user.ID, "Renamed", now); err != nil {
		t.Fatal(err)
	}
	if err := s.RenameUser(ctx, user.ID, "RENAMED", now); err != nil {
		t.Fatalf("same-key rename: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB(t, reopened)
	s = &Store{db: reopened}
	if got, err := s.WebProfile(ctx, user.ID); err != nil || got != (WebProfile{Username: "RENAMED", Language: WebLanguageEnglish, HasAvatar: true}) {
		t.Fatalf("reopened profile = %+v, %v", got, err)
	}
	if got, err := s.WebAvatar(ctx, user.ID); err != nil || !bytes.Equal(got, avatar.Bytes()) {
		t.Fatalf("reopened avatar mismatch: %v", err)
	}
	if _, err := s.FindUserByUsername(ctx, user.Username); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("old login key still exists: %v", err)
	}
	user.Username = "RENAMED"
	if got, err := s.FindUserByUsername(ctx, "renamed"); err != nil || got != user {
		t.Fatalf("reopened username lookup did not return the original account: %v", err)
	}
	if got, err := s.FindActiveSession(ctx, token, now); err != nil || got != user.ID {
		t.Fatalf("reopened session user ID = %q, %v; want %q", got, err, user.ID)
	}
}
