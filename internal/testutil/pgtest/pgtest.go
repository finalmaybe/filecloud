// Package pgtest gives contract tests a fresh database on a disposable local PostgreSQL server.
package pgtest

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// The full platform matrix includes SQLite-specific tests using the shared
// fixtures. Only the TestPostgres group uses PostgreSQL there; the separate
// PostgreSQL gate runs the portable subset against the same backend as well.
func Backend(t testing.TB) string {
	t.Helper()
	if os.Getenv("FILECLOUD_TEST_POSTGRES_SOCKET") == "" ||
		os.Getenv("FILECLOUD_PLATFORM_MATRIX_CHILD") == "1" && !strings.HasPrefix(t.Name(), "TestPostgres") {
		return "sqlite"
	}
	file := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(file, []byte(NewDatabase(t)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FILECLOUD_POSTGRES_DSN_FILE", file)
	return "postgres"
}

// NewDatabase provisions an isolated test database and removes it after the test.
func NewDatabase(t testing.TB) string {
	t.Helper()
	socket := os.Getenv("FILECLOUD_TEST_POSTGRES_SOCKET")
	if socket == "" {
		t.Skip("requires FILECLOUD_TEST_POSTGRES_SOCKET")
	}
	u := &url.URL{Scheme: "postgres", Path: "/postgres", RawQuery: url.Values{
		"host": {socket}, "user": {"postgres"}, "sslmode": {"disable"}, "connect_timeout": {"5"},
	}.Encode()}
	admin, err := sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	var id [12]byte
	rand.Read(id[:])
	name := "fc_test_" + hex.EncodeToString(id[:])
	if _, err := admin.ExecContext(t.Context(), "CREATE DATABASE "+name+" TEMPLATE template0 ENCODING 'UTF8'"); err != nil {
		t.Fatalf("create PostgreSQL fixture: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(ctx, "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("drop PostgreSQL fixture: %v", err)
		}
	})
	u.Path = "/" + name
	return u.String()
}
