package storage

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/mingming-cn/filecloud/internal/testutil/pgtest"
)

func openPostgresSchemaTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("pgx", pgtest.NewDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	// Keep session settings on the same connection, and deliberately omit
	// filecloud from search_path to exercise qualification in the schema code.
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	postgresSchemaTestExec(t, db, `SET search_path = pg_catalog`)
	return db
}

func postgresSchemaTestExec(t *testing.T, db *sql.DB, statement string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), statement, args...); err != nil {
		t.Fatal(err)
	}
}

func postgresSchemaTestScalar[T comparable](t *testing.T, db *sql.DB, query string, args ...any) T {
	t.Helper()
	var value T
	if err := db.QueryRowContext(t.Context(), query, args...).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func requirePostgresSchemaError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

func TestPostgresSchemaLifecycle(t *testing.T) {
	ctx := t.Context()
	db := openPostgresSchemaTestDB(t)
	const storeID = "store-a"

	requirePostgresSchemaError(t, postgresSchema(ctx, db, storeID, false, true), "not initialized")
	requirePostgresSchemaError(t, postgresSchema(ctx, db, storeID, true, false), "not initialized")
	broken := []string{postgresSchemaP1 + ` SELECT no_such_column;`}
	requirePostgresSchemaError(t, migratePostgresSchema(ctx, db, storeID, true, true, broken), "apply PostgreSQL metadata migration 1")
	if postgresSchemaTestScalar[bool](t, db, `SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = 'filecloud')`) {
		t.Fatal("failed baseline left a schema behind")
	}

	postgresSchemaTestExec(t, db, `CREATE SCHEMA filecloud`)
	for _, object := range []struct{ create, drop string }{
		{`CREATE TABLE filecloud.unknown (id integer)`, `DROP TABLE filecloud.unknown`},
		{`CREATE SEQUENCE filecloud.unknown`, `DROP SEQUENCE filecloud.unknown`},
		{`CREATE VIEW filecloud.unknown AS SELECT 1`, `DROP VIEW filecloud.unknown`},
		{`CREATE TYPE filecloud.unknown AS ENUM ('x')`, `DROP TYPE filecloud.unknown`},
		{`CREATE FUNCTION filecloud.unknown() RETURNS integer LANGUAGE SQL AS 'SELECT 1'`, `DROP FUNCTION filecloud.unknown()`},
	} {
		postgresSchemaTestExec(t, db, object.create)
		requirePostgresSchemaError(t, postgresSchema(ctx, db, storeID, true, true), "not empty")
		postgresSchemaTestExec(t, db, object.drop)
	}
	if err := postgresSchema(ctx, db, storeID, true, true); err != nil {
		t.Fatal(err)
	}
	postgresSchemaTestExec(t, db, `UPDATE filecloud.schema_migrations SET applied_at = 'original' WHERE version = 1`)
	if err := postgresSchema(ctx, db, storeID, true, true); err != nil {
		t.Fatalf("resume committed P1: %v", err)
	}
	if got := postgresSchemaTestScalar[string](t, db, `SELECT applied_at FROM filecloud.schema_migrations WHERE version = 1`); got != "original" {
		t.Fatalf("resume rewrote P1 history: %q", got)
	}
	requirePostgresSchemaError(t, postgresSchema(ctx, db, "wrong", false, true), "does not match")
	requirePostgresSchemaError(t, postgresSchema(ctx, db, "wrong", true, true), "does not match")
	postgresSchemaTestExec(t, db, `DELETE FROM filecloud.store_identity`)
	requirePostgresSchemaError(t, postgresSchema(ctx, db, storeID, true, true), "no valid store identity")
	postgresSchemaTestExec(t, db, `INSERT INTO filecloud.store_identity VALUES (1, $1)`, storeID)

	postgresSchemaTestExec(t, db, `SET default_transaction_read_only = on`)
	if err := postgresSchema(ctx, db, storeID, false, false); err != nil {
		t.Fatalf("check schema with a read-only connection: %v", err)
	}
	postgresSchemaTestExec(t, db, `SET default_transaction_read_only = off`)

	postgresSchemaTestExec(t, db, `DELETE FROM filecloud.schema_migrations WHERE version>1`)
	const p2 = `CREATE TABLE filecloud.p2 (id integer)`
	p3 := `CREATE TABLE filecloud.p3 (id integer); SELECT no_such_column;`
	migrations := []string{postgresSchemaP1, p2, p3}
	postgresSchemaTestExec(t, db, `INSERT INTO filecloud.schema_migrations VALUES (3, 'future or gap')`)
	requirePostgresSchemaError(t, migratePostgresSchema(ctx, db, storeID, false, true, migrations[:2]), "newer than supported")
	requirePostgresSchemaError(t, migratePostgresSchema(ctx, db, storeID, false, false, migrations[:2]), "newer than supported")
	requirePostgresSchemaError(t, migratePostgresSchema(ctx, db, storeID, false, true, migrations), "unexpected version 3 (expected 2)")
	postgresSchemaTestExec(t, db, `DELETE FROM filecloud.schema_migrations`)
	requirePostgresSchemaError(t, postgresSchema(ctx, db, storeID, true, true), "history is empty")
	postgresSchemaTestExec(t, db, `INSERT INTO filecloud.schema_migrations VALUES (1, 'original')`)
	requirePostgresSchemaError(t, migratePostgresSchema(ctx, db, storeID, false, false, migrations), "requires migration")
	requirePostgresSchemaError(t, migratePostgresSchema(ctx, db, storeID, false, true, migrations), "apply PostgreSQL metadata migration 3")
	if postgresSchemaTestScalar[bool](t, db, `SELECT to_regclass('filecloud.p2') IS NOT NULL OR to_regclass('filecloud.p3') IS NOT NULL`) ||
		postgresSchemaTestScalar[int](t, db, `SELECT count(*) FROM filecloud.schema_migrations`) != 1 {
		t.Fatal("rejected/failed migration changed DDL or history")
	}
	if err := migratePostgresSchema(ctx, db, storeID, false, true, migrations[:2]); err != nil {
		t.Fatalf("apply P2 from P1: %v", err)
	}
	if !postgresSchemaTestScalar[bool](t, db, `SELECT to_regclass('filecloud.p2') IS NOT NULL`) ||
		postgresSchemaTestScalar[int](t, db, `SELECT max(version) FROM filecloud.schema_migrations`) != 2 {
		t.Fatal("P2 did not commit DDL and history")
	}
}

func TestPostgresSchemaP1(t *testing.T) {
	db := openPostgresSchemaTestDB(t)
	ctx := t.Context()
	if err := postgresSchema(ctx, db, "store-a", true, true); err != nil {
		t.Fatal(err)
	}
	if !postgresSchemaTestScalar[bool](t, db, `SELECT webdav_enabled = 0 AND history_global_capacity = 50
		AND history_user_capacity = 20 FROM filecloud.server_settings WHERE id = 1`) ||
		!postgresSchemaTestScalar[bool](t, db, `SELECT trash_days = 30 AND history_days = 60 FROM filecloud.retention_defaults WHERE id = 1`) {
		t.Fatal("incorrect P1 defaults")
	}

	const insertUser = `INSERT INTO filecloud.users(id, username, username_key, password_hash, created_at, updated_at)
		VALUES ($1, $2, $3, 'old-hash', '2026-01-01T00:00:00.000000000Z', '2026-01-01T00:00:00.000000000Z')`
	const name = "é\x00名"
	postgresSchemaTestExec(t, db, insertUser, "owner-a", []byte(name), []byte("key\x00a"))
	postgresSchemaTestExec(t, db, insertUser, "owner-b", []byte(name), []byte("key\x00b"))
	_, err := db.ExecContext(ctx, insertUser, "owner-c", []byte(name), []byte("key\x00a"))
	requirePostgresSchemaError(t, err, "users_username_key_key")
	if got := postgresSchemaTestScalar[string](t, db, `SELECT username FROM filecloud.users WHERE id = 'owner-a'`); got != name {
		t.Fatalf("username = %q", got)
	}
	postgresSchemaTestExec(t, db, `INSERT INTO filecloud.libraries(id, owner_user_id, name, name_key, created_at, updated_at)
		SELECT 'lib', id, $1, $1, created_at, updated_at FROM filecloud.users`, []byte(name))
	const insertDAV = `INSERT INTO filecloud.dav_credentials(id, owner, library, name, secret, created, expires)
		VALUES ($1, $2, 'lib', $3, $4, 2200000000, 2300000000)`
	postgresSchemaTestExec(t, db, insertDAV, "dav-a", "owner-a", []byte(name), make([]byte, 32))
	postgresSchemaTestExec(t, db, insertDAV, "dav-b", "owner-b", []byte(name), make([]byte, 32))
	postgresSchemaTestExec(t, db, `INSERT INTO filecloud.dav_locks(token, credential, path, deep, expires)
		VALUES ('lock-a', 'dav-a', '/a', 0, 2300000000), ('lock-b', 'dav-b', '/b', 1, 2300000000)`)
	if !postgresSchemaTestScalar[bool](t, db, `SELECT l.name = $1 AND l.name_key = $1 AND d.name = $1
		FROM filecloud.libraries l JOIN filecloud.dav_credentials d ON (d.owner, d.library) = (l.owner_user_id, l.id)
		WHERE d.id = 'dav-a'`, []byte(name)) {
		t.Fatal("library name/key or DAV name did not round trip")
	}
	if got := postgresSchemaTestScalar[int64](t, db, `INSERT INTO filecloud.access_tokens(user_id, token_hash, device_name, created_at, expires_at)
		VALUES ('owner-a', $1, $2, 'a', 'b') RETURNING id`, make([]byte, 32), []byte(name)); got < 1 {
		t.Fatalf("generated token ID = %d", got)
	}
	if got := postgresSchemaTestScalar[string](t, db, `SELECT device_name FROM filecloud.access_tokens`); got != name {
		t.Fatalf("device name = %q", got)
	}
	postgresSchemaTestExec(t, db, `INSERT INTO filecloud.upload_charges(user_id, accepted_at, bytes) VALUES
		('owner-a', 1900000000000000000, 5000000000)`)
	if got := postgresSchemaTestScalar[int64](t, db, `SELECT bytes FROM filecloud.upload_charges WHERE accepted_at = 1900000000000000000`); got != 5000000000 {
		t.Fatalf("upload bytes = %d", got)
	}

	postgresSchemaTestExec(t, db, `UPDATE filecloud.users SET password_hash = 'new-hash' WHERE id = 'owner-a'`)
	if got := postgresSchemaTestScalar[int](t, db, `SELECT revoked FROM filecloud.dav_credentials WHERE id = 'dav-a'`); got != 1 {
		t.Fatalf("password update left the DAV credential active: revoked = %d", got)
	}
	if got := postgresSchemaTestScalar[string](t, db, `SELECT token FROM filecloud.dav_locks`); got != "lock-b" {
		t.Fatalf("password update should remove only the revoked credential's lock: %q", got)
	}

	postgresSchemaTestExec(t, db, `INSERT INTO filecloud.published_commits(owner_user_id, library_id, commit_id) VALUES ('owner-b', 'lib', 'commit')`)
	const insertDeleted = `INSERT INTO filecloud.deleted_file_versions(owner_user_id, library_id, path, commit_id)
		VALUES ($1, 'lib', 'path', 'commit')`
	_, err = db.ExecContext(ctx, insertDeleted, "owner-a")
	var state interface{ SQLState() string }
	if !errors.As(err, &state) || state.SQLState() != "23503" {
		t.Fatalf("cross-owner deleted-file reference: %v", err)
	}
	postgresSchemaTestExec(t, db, insertDeleted, "owner-b")

	postgresSchemaTestExec(t, db, `UPDATE filecloud.retention_defaults SET history_days = 36500`)
	trashID := postgresSchemaTestScalar[int64](t, db, `INSERT INTO filecloud.trash_entries(owner, library, path, kind,
		object_id, modified, source, deleted_at, expires_at) VALUES
		('owner-a', 'lib', 'path', 'Directory', 'directory', 'time', 'commit', 2200000000, 2300000000) RETURNING id`)
	postgresSchemaTestExec(t, db, `INSERT INTO filecloud.trash_versions(trash_id, path, source, object_id, modified, change)
		VALUES ($1, 'path/file', 'commit', 'file', 'time', 'modified')`, trashID)
	if got := postgresSchemaTestScalar[int](t, db, `SELECT count(*) FROM filecloud.trash_content WHERE expires_at = 2300000000`); got != 2 {
		t.Fatalf("in-bin content count = %d", got)
	}
	postgresSchemaTestExec(t, db, `UPDATE filecloud.trash_entries SET restored = 2200000000 WHERE id = $1`, trashID)
	const archiveExpiry = `SELECT expires_at FROM filecloud.trash_content WHERE kind = 'File' AND object_id = 'file'`
	if got := postgresSchemaTestScalar[int64](t, db, archiveExpiry); got != 2_200_000_000+86_400*36_500 {
		t.Fatalf("restored archive deadline = %d", got)
	}
	postgresSchemaTestExec(t, db, `UPDATE filecloud.libraries SET history_days = -1 WHERE owner_user_id = 'owner-a'`)
	if got := postgresSchemaTestScalar[int64](t, db, archiveExpiry); got != 253_402_300_799 {
		t.Fatalf("permanent archive deadline = %d", got)
	}
	postgresSchemaTestExec(t, db, `DELETE FROM filecloud.users WHERE id = 'owner-a'`)
	if got := postgresSchemaTestScalar[int](t, db, `SELECT count(*) FROM filecloud.trash_versions`); got != 0 {
		t.Fatalf("account deletion left archived versions: %d", got)
	}
	if got := postgresSchemaTestScalar[int](t, db, `SELECT count(*) FROM filecloud.deleted_file_versions`); got != 1 {
		t.Fatalf("account deletion affected the other owner: %d", got)
	}
}
