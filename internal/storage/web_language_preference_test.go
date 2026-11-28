package storage

import (
	"crypto/sha256"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestWebLanguagePreferenceMigrationAndPersistence(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), _databaseName)
	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB(t, db)
	store := &Store{db: db}
	migrations := metadataMigrations()
	if err := migrate(ctx, db, migrations[:11]); err != nil {
		t.Fatalf("prepare version 11 schema: %v", err)
	}
	user := User{ID: "legacy-id", Username: "legacy", PasswordHash: "hash"}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := store.CreateUser(ctx, user, now); err != nil {
		t.Fatal(err)
	}
	tokenHash := sha256.Sum256([]byte("legacy-session"))
	if err := store.CreateSession(ctx, user.ID, tokenHash, "Web", now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, db, migrations); err != nil {
		t.Fatalf("migrate Web language preference: %v", err)
	}
	assertWebLanguagePreference(t, store, user.ID, WebLanguageAuto)
	if got, err := store.FindUserByUsername(ctx, user.Username); err != nil || got != user {
		t.Fatalf("upgraded user = %+v, %v; want %+v", got, err, user)
	}
	if got, err := store.FindActiveSession(ctx, tokenHash, now); err != nil || got != user.ID {
		t.Fatalf("upgraded session user ID = %q, %v; want %q", got, err, user.ID)
	}
	for _, invalid := range []any{nil, "fr"} {
		if _, err := db.ExecContext(ctx, `UPDATE users SET web_language_preference = ? WHERE id = ?`, invalid, user.ID); err == nil {
			t.Errorf("schema accepted invalid Web language preference %v", invalid)
		}
	}
	if err := store.SetWebLanguagePreference(ctx, user.ID, WebLanguageEnglish); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB(t, reopened)
	if err := migrate(ctx, reopened, migrations); err != nil {
		t.Fatalf("reopen current schema: %v", err)
	}
	assertWebLanguagePreference(t, &Store{db: reopened}, user.ID, WebLanguageEnglish)
}

func TestWebLanguagePreferenceIsScopedToUserID(t *testing.T) {
	ctx := t.Context()
	store := openAccountStore(t)
	defer closeAccountStore(t, store)
	now := time.Now()
	alice := User{ID: "alice-id", Username: "alice", PasswordHash: "hash"}
	bob := User{ID: "bob-id", Username: "bob", PasswordHash: "hash"}
	for _, user := range []User{alice, bob} {
		if err := store.CreateUser(ctx, user, now); err != nil {
			t.Fatal(err)
		}
		assertWebLanguagePreference(t, store, user.ID, WebLanguageAuto)
	}
	if err := store.SetWebLanguagePreference(ctx, alice.ID, WebLanguageChinese); err != nil {
		t.Fatal(err)
	}
	assertWebLanguagePreference(t, store, alice.ID, WebLanguageChinese)
	assertWebLanguagePreference(t, store, bob.ID, WebLanguageAuto)
	if err := store.SetWebLanguagePreference(ctx, bob.ID, WebLanguageEnglish); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []WebLanguagePreference{"", "browser", "fr", "en-US", "ZH", " en"} {
		if err := store.SetWebLanguagePreference(ctx, alice.ID, invalid); !errors.Is(err, ErrInvalidWebLanguagePreference) {
			t.Errorf("set invalid preference %q: %v; want ErrInvalidWebLanguagePreference", invalid, err)
		}
	}
	assertWebLanguagePreference(t, store, alice.ID, WebLanguageChinese)
	// Repeating the same choice should succeed, including a reset to the default.
	for range 2 {
		if err := store.SetWebLanguagePreference(ctx, alice.ID, WebLanguageAuto); err != nil {
			t.Fatal(err)
		}
	}
	assertWebLanguagePreference(t, store, alice.ID, WebLanguageAuto)
	assertWebLanguagePreference(t, store, bob.ID, WebLanguageEnglish)
	if err := store.DeleteAccount(ctx, bob.ID, 0); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", alice.Username, bob.ID} {
		if _, err := store.WebLanguagePreference(ctx, id); !errors.Is(err, ErrUserNotFound) {
			t.Errorf("read unknown user ID %q: %v; want ErrUserNotFound", id, err)
		}
		if err := store.SetWebLanguagePreference(ctx, id, WebLanguageChinese); !errors.Is(err, ErrUserNotFound) {
			t.Errorf("write unknown user ID %q: %v; want ErrUserNotFound", id, err)
		}
	}
	bob.ID = "new-bob-id"
	if err := store.CreateUser(ctx, bob, now); err != nil {
		t.Fatal(err)
	}
	assertWebLanguagePreference(t, store, bob.ID, WebLanguageAuto)
	assertWebLanguagePreference(t, store, alice.ID, WebLanguageAuto)
}

func assertWebLanguagePreference(t *testing.T, store *Store, userID string, want WebLanguagePreference) {
	t.Helper()
	if got, err := store.WebLanguagePreference(t.Context(), userID); err != nil || got != want {
		t.Fatalf("Web language preference for %q = %q, %v; want %q", userID, got, err, want)
	}
}
