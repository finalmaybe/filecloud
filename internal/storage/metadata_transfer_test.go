package storage

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mingming-cn/filecloud/internal/testutil/pgtest"
)

func TestPostgresMetadataTransferPreservesObjectsAndOpensPairedStore(t *testing.T) {
	ctx := t.Context()
	pg := newMetadataTransferTestTarget(t)
	dataDir := newMetadataTransferTestSource(t)
	store, err := OpenForServe(ctx, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if store != nil {
			store.Close()
		}
	}()
	now := time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)
	const owner = _gcTestOwnerA
	user := User{ID: owner, Username: "Á\x00lice", PasswordHash: "password-hash-canary"}
	if err := store.CreateUser(ctx, user, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.CreateLibrary(ctx, Library{ID: _gcTestLibrary, OwnerUserID: owner, Name: "目录\x00名称"}, now); err != nil {
		t.Fatal(err)
	}
	token := sha256.Sum256([]byte("transfer-test-token"))
	if err := store.CreateVerifiedSession(ctx, user, token, "device\x00tag", "CLI", now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	base := putGCTestGraph(t, store, owner, _gcTestLibrary, []byte("base"), nil, now, false)
	current := putGCTestGraph(t, store, owner, _gcTestLibrary, []byte("current"), []string{base.commitID}, now.Add(time.Second), false)
	published, err := store.UpdateLibraryHead(ctx, owner, _gcTestLibrary, nil, 0, base.commitID, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	published, err = store.UpdateLibraryHead(ctx, owner, _gcTestLibrary, published.HeadCommitID, published.HeadVersion, current.commitID, nil, now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	// A clean standalone file with a WAL-mode header is supported as well.
	var journalMode string
	if err := store.db.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&journalMode); err != nil || journalMode != "wal" {
		t.Fatalf("enable SQLite WAL mode: %q %v", journalMode, err)
	}
	closeAccountStore(t, store)
	store = nil
	assertTransferPathAbsent(t, filepath.Join(dataDir, _databaseName+"-wal"))
	assertTransferPathAbsent(t, filepath.Join(dataDir, _databaseName+"-shm"))

	originalReport := metadataTransferIntegrityReport(t, dataDir)
	// A normal read-only integrity check can leave WAL sidecars; let SQLite
	// close a writable connection before taking the standalone migration input.
	store, err = OpenForServe(ctx, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	closeAccountStore(t, store)
	store = nil
	before := readMetadataTransferFile(t, filepath.Join(dataDir, _databaseName))
	counts, err := MigrateSQLiteToPostgres(ctx, dataDir, true)
	if err != nil || counts["users"] != 1 || counts["access_tokens"] != 1 || counts["published_commits"] != 2 {
		t.Fatalf("dry-run counts = %v, %v", counts, err)
	}
	assertPristineMetadataTransferSource(t, dataDir, before)
	assertTransferPathAbsent(t, filepath.Join(dataDir, _databaseName+"-wal"))
	assertTransferPathAbsent(t, filepath.Join(dataDir, _databaseName+"-shm"))
	assertMetadataTransferNoSchema(t, pg)

	actual, err := MigrateSQLiteToPostgres(ctx, dataDir, false)
	if err != nil || !reflect.DeepEqual(actual, counts) {
		t.Fatalf("migration counts = %v, %v; want %v", actual, err, counts)
	}
	assertTransferPathAbsent(t, filepath.Join(dataDir, _databaseName))
	backup := readMetadataTransferFile(t, filepath.Join(dataDir, _sqliteTransferBackupName))
	if !bytes.Equal(backup, before) {
		t.Fatal("SQLite backup is not byte-identical to source")
	}
	marker, sqliteExists, err := identifyMetadata(dataDir)
	if err != nil || sqliteExists || marker == nil || marker.State != _postgresReady || marker.StoreID != postgresSchemaTestScalar[string](t, pg, `SELECT store_id FROM filecloud.store_identity`) {
		t.Fatalf("migration did not publish a matching ready marker: %+v, %v", marker, err)
	}
	if got := metadataTransferIntegrityReport(t, dataDir); !reflect.DeepEqual(got, originalReport) {
		t.Fatalf("object integrity changed: got %+v, want %+v", got, originalReport)
	}
	store, err = OpenForServe(ctx, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if store.backend != _metadataPostgres {
		t.Fatalf("backend = %s", store.backend)
	}
	if err := store.CheckReady(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := store.GetLibrary(ctx, owner, _gcTestLibrary)
	if err != nil || !reflect.DeepEqual(got, published) {
		t.Fatalf("migrated Head = %+v, %v; want %+v", got, err, published)
	}
	if found, err := store.FindUserByUsername(ctx, "a\u0301\x00lice"); err != nil || found != user {
		t.Fatalf("migrated user mismatch: %v", err)
	}
	if _, err := store.FindActiveSession(ctx, token, now.Add(time.Minute)); err != nil {
		t.Fatalf("existing session no longer works: %v", err)
	}
	assertGCCommitGraphReadable(t, store, owner, current.commitID)
	closeAccountStore(t, store)
	store = nil
	requirePostgresSchemaError(t, migrateMetadataTransferError(t, dataDir, false), "requires an initialized SQLite")
}

func TestPostgresMetadataTransferPreflightProtectsTarget(t *testing.T) {
	pg := newMetadataTransferTestTarget(t)
	dataDir := newMetadataTransferTestSource(t)
	before := readMetadataTransferFile(t, filepath.Join(dataDir, _databaseName))

	locked, err := loadPostgresConfig(false, MetadataOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ownership, err := takePostgresOwnership(t.Context(), locked)
	if err != nil {
		t.Fatal(err)
	}
	err = migrateMetadataTransferError(t, dataDir, true)
	if closeErr := ownership.close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	requirePostgresSchemaError(t, err, "database is locked by another process")

	postgresSchemaTestExec(t, pg, `CREATE TABLE public.unrelated (id integer)`)
	requirePostgresSchemaError(t, migrateMetadataTransferError(t, dataDir, true), "not an empty dedicated database")
	postgresSchemaTestExec(t, pg, `DROP TABLE public.unrelated`)
	assertMetadataTransferNoSchema(t, pg)
	if err := postgresSchema(t.Context(), pg, "existing-store", true, true); err != nil {
		t.Fatal(err)
	}
	postgresSchemaTestExec(t, pg, `INSERT INTO filecloud.schema_migrations VALUES (99, 'future')`)
	for _, dryRun := range []bool{true, false} {
		requirePostgresSchemaError(t, migrateMetadataTransferError(t, dataDir, dryRun), "filecloud schema is not empty")
	}
	if version := postgresSchemaTestScalar[int](t, pg, `SELECT MAX(version) FROM filecloud.schema_migrations`); version != 99 {
		t.Fatalf("existing target schema was modified: %d", version)
	}
	if id := postgresSchemaTestScalar[string](t, pg, `SELECT store_id FROM filecloud.store_identity`); id != "existing-store" {
		t.Fatalf("target identity was modified: %q", id)
	}
	assertPristineMetadataTransferSource(t, dataDir, before)
}

func TestPostgresMetadataTransferRejectsPublicACLsAndPublications(t *testing.T) {
	pg := newMetadataTransferTestTarget(t)
	dataDir := newMetadataTransferTestSource(t)
	before := readMetadataTransferFile(t, filepath.Join(dataDir, _databaseName))
	refuse := func(want string) {
		t.Helper()
		for _, dryRun := range []bool{true, false} {
			requirePostgresSchemaError(t, migrateMetadataTransferError(t, dataDir, dryRun), want)
		}
		assertPristineMetadataTransferSource(t, dataDir, before)
		if postgresSchemaTestScalar[bool](t, pg, `SELECT to_regclass('filecloud.users') IS NOT NULL`) {
			t.Fatal("rejected target was initialized")
		}
	}
	postgresSchemaTestExec(t, pg, `CREATE PUBLICATION migration_empty`)
	refuse("not an empty dedicated database")
	postgresSchemaTestExec(t, pg, `DROP PUBLICATION migration_empty`)
	postgresSchemaTestExec(t, pg, `ALTER DEFAULT PRIVILEGES GRANT SELECT ON TABLES TO PUBLIC`)
	refuse("must not grant PUBLIC relation privileges")
	postgresSchemaTestExec(t, pg, `ALTER DEFAULT PRIVILEGES REVOKE SELECT ON TABLES FROM PUBLIC`)
	postgresSchemaTestExec(t, pg, `ALTER DEFAULT PRIVILEGES GRANT CREATE ON SCHEMAS TO PUBLIC`)
	refuse("must not grant PUBLIC relation privileges")
	postgresSchemaTestExec(t, pg, `ALTER DEFAULT PRIVILEGES REVOKE CREATE ON SCHEMAS FROM PUBLIC`)
	assertMetadataTransferNoSchema(t, pg)

	postgresSchemaTestExec(t, pg, `CREATE SCHEMA filecloud; GRANT CREATE ON SCHEMA filecloud TO PUBLIC`)
	refuse("must not grant PUBLIC relation privileges")
	postgresSchemaTestExec(t, pg, `REVOKE CREATE ON SCHEMA filecloud FROM PUBLIC; ALTER DEFAULT PRIVILEGES IN SCHEMA filecloud GRANT SELECT ON TABLES TO PUBLIC`)
	refuse("must not grant PUBLIC relation privileges")
	postgresSchemaTestExec(t, pg, `ALTER DEFAULT PRIVILEGES IN SCHEMA filecloud REVOKE SELECT ON TABLES FROM PUBLIC`)
	if _, err := MigrateSQLiteToPostgres(t.Context(), dataDir, false); err != nil {
		t.Fatalf("empty target should be writable with safe ACLs: %v", err)
	}
}

func TestPostgresMetadataTransferChecksActualRelationACLs(t *testing.T) {
	pg := newMetadataTransferTestTarget(t)
	ctx := t.Context()
	if err := postgresSchema(ctx, pg, "already-built-p1", true, true); err != nil {
		t.Fatal(err)
	}
	postgresSchemaTestExec(t, pg, `GRANT SELECT ON filecloud.users TO PUBLIC`)
	tx := metadataTransferTx(t, pg, &sql.TxOptions{ReadOnly: true})
	requirePostgresSchemaError(t, checkTransferPostgresACLs(ctx, tx), "must not grant PUBLIC relation privileges")
}

func TestPostgresMetadataTransferCopyFailureRollsBackSchemaAndKeepsSQLite(t *testing.T) {
	pg := newMetadataTransferTestTarget(t)
	dataDir := newMetadataTransferTestSource(t)
	db, err := openDB(filepath.Join(dataDir, _databaseName))
	if err != nil {
		t.Fatal(err)
	}
	// A SQLite text ID can contain NUL, which P1 deliberately cannot represent.
	if _, err := db.Exec(`INSERT INTO users(id, username, username_key, password_hash, created_at, updated_at) VALUES (?, 'test', 'test', 'private-hash-canary', '', '')`, "private-id-canary\x00"); err != nil {
		t.Fatal(err)
	}
	closeDB(t, db)
	before := readMetadataTransferFile(t, filepath.Join(dataDir, _databaseName))
	if _, err := MigrateSQLiteToPostgres(t.Context(), dataDir, true); err != nil {
		t.Fatal(err)
	}
	err = migrateMetadataTransferError(t, dataDir, false)
	requirePostgresSchemaError(t, err, "users.id")
	if strings.Contains(err.Error(), "canary") {
		t.Fatal("copy failure exposed business data")
	}
	assertMetadataTransferNoSchema(t, pg)
	assertPristineMetadataTransferSource(t, dataDir, before)
	assertMetadataTransferSQLiteOpens(t, dataDir)
}

func TestPostgresMetadataTransferLostCommitAckCannotActivateStaleTarget(t *testing.T) {
	pg := newMetadataTransferTestTarget(t)
	dataDir := newMetadataTransferTestSource(t)
	before := readMetadataTransferFile(t, filepath.Join(dataDir, _databaseName))
	_, err := migrateSQLiteToPostgres(t.Context(), dataDir, false, MetadataOptions{}, func(tx *sql.Tx) error {
		return lostAckTx{tx}.Commit()
	})
	requirePostgresSchemaError(t, err, "commit not confirmed; SQLite remains active")
	assertPristineMetadataTransferSource(t, dataDir, before)
	if users := postgresSchemaTestScalar[int](t, pg, `SELECT COUNT(*) FROM filecloud.users`); users != 0 {
		t.Fatalf("unexpected target users after committed import: %d", users)
	}

	store, err := OpenForServe(t.Context(), dataDir)
	if err != nil {
		t.Fatal(err)
	}
	createErr := store.CreateUser(t.Context(), User{ID: "current", Username: "new-source-user", PasswordHash: "hash"}, time.Now())
	closeAccountStore(t, store)
	if createErr != nil {
		t.Fatal(createErr)
	}
	requirePostgresSchemaError(t, migrateMetadataTransferError(t, dataDir, false), "filecloud schema is not empty")
	assertTransferPathAbsent(t, filepath.Join(dataDir, _metadataMarkerName))
	fresh := newMetadataTransferTestTarget(t)
	counts, err := MigrateSQLiteToPostgres(t.Context(), dataDir, false)
	if err != nil || counts["users"] != 1 || postgresSchemaTestScalar[string](t, fresh, `SELECT id FROM filecloud.users`) != "current" {
		t.Fatalf("retry with fresh target missed newer source data: %v, %v", counts, err)
	}
}

func TestPostgresMetadataTransferInterruptedActivationCanRevertToSQLite(t *testing.T) {
	pg := newMetadataTransferTestTarget(t)
	dataDir := newMetadataTransferTestSource(t)
	before := readMetadataTransferFile(t, filepath.Join(dataDir, _databaseName))
	blocked := filepath.Join(dataDir, _metadataMarkerTemp)
	_, err := migrateSQLiteToPostgres(t.Context(), dataDir, false, MetadataOptions{}, func(tx *sql.Tx) error {
		if err := tx.Commit(); err != nil {
			return err
		}
		if err := os.Mkdir(blocked, 0o700); err != nil {
			t.Fatal(err)
		}
		return nil
	})
	requirePostgresSchemaError(t, err, "local activation failed")
	assertPristineMetadataTransferSource(t, dataDir, before)
	assertMetadataTransferSQLiteOpens(t, dataDir)
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}

	// Reproduce the durable on-disk state left by interruption between marker
	// publication and archiving the original metadata.db.
	id := postgresSchemaTestScalar[string](t, pg, `SELECT store_id FROM filecloud.store_identity`)
	if err := writeMetadataMarker(dataDir, metadataMarker{Backend: _metadataPostgres, StoreID: id, State: _postgresReady}); err != nil {
		t.Fatal(err)
	}
	assertMetadataNonInitError(t, dataDir, "both the metadata backend marker and metadata.db")
	requirePostgresSchemaError(t, Init(t.Context(), dataDir), "both the metadata backend marker and metadata.db")
	requirePostgresSchemaError(t, migrateMetadataTransferError(t, dataDir, false), "both the metadata backend marker and metadata.db")
	// Documented rollback: only move the new marker, not metadata.db or objects.
	if err := os.Rename(filepath.Join(dataDir, _metadataMarkerName), filepath.Join(dataDir, "interrupted-postgres-marker.json")); err != nil {
		t.Fatal(err)
	}
	if err := syncDirectory(dataDir); err != nil {
		t.Fatal(err)
	}
	assertMetadataTransferSQLiteOpens(t, dataDir)
	assertPristineMetadataTransferSource(t, dataDir, before)
	requirePostgresSchemaError(t, migrateMetadataTransferError(t, dataDir, false), "filecloud schema is not empty")
}

func TestMetadataTransferRefusesUnstableOrUnsupportedSQLite(t *testing.T) {
	t.Setenv(PostgresDSNFileEnv, "")
	dataDir := newMetadataTransferTestSource(t)
	ctx := t.Context()
	store, err := OpenForServe(ctx, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	err = migrateMetadataTransferError(t, dataDir, true)
	closeAccountStore(t, store)
	requirePostgresSchemaError(t, err, "data directory is locked by another process")

	for _, name := range []string{_databaseName + "-wal", _databaseName + "-shm", _databaseName + "-journal", _sqliteTransferBackupName} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(dataDir, name)
			data := []byte("do not touch")
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			want := "sidecars"
			if name == _sqliteTransferBackupName {
				want = "backup already exists"
			}
			for _, dryRun := range []bool{true, false} {
				requirePostgresSchemaError(t, migrateMetadataTransferError(t, dataDir, dryRun), want)
			}
			if got := readMetadataTransferFile(t, path); !bytes.Equal(got, data) {
				t.Fatal("preflight modified an unexpected file")
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		})
	}
	db, err := openDB(filepath.Join(dataDir, _databaseName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO schema_migrations SELECT 16, applied_at FROM schema_migrations WHERE version=15`); err != nil {
		t.Fatal(err)
	}
	closeDB(t, db)
	before := readMetadataTransferFile(t, filepath.Join(dataDir, _databaseName))
	for _, dryRun := range []bool{true, false} {
		requirePostgresSchemaError(t, migrateMetadataTransferError(t, dataDir, dryRun), "requires complete SQLite schema v15")
	}
	assertPristineMetadataTransferSource(t, dataDir, before)
}

func TestMetadataTransferChecksSourceTableLayoutBeforeTarget(t *testing.T) {
	t.Setenv(PostgresDSNFileEnv, "")
	dataDir := newMetadataTransferTestSource(t)
	db, err := openDB(filepath.Join(dataDir, _databaseName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE private_canary (id integer)`); err != nil {
		t.Fatal(err)
	}
	closeDB(t, db)
	before := readMetadataTransferFile(t, filepath.Join(dataDir, _databaseName))
	for _, dryRun := range []bool{true, false} {
		err := migrateMetadataTransferError(t, dataDir, dryRun)
		requirePostgresSchemaError(t, err, "unexpected SQLite table")
		if strings.Contains(err.Error(), "canary") {
			t.Fatal("migration error exposed a source table identifier")
		}
	}
	assertPristineMetadataTransferSource(t, dataDir, before)
}

func newMetadataTransferTestSource(t *testing.T) string {
	t.Helper()
	dataDir := filepath.Join(t.TempDir(), "data")
	if err := Init(t.Context(), dataDir); err != nil {
		t.Fatal(err)
	}
	return dataDir
}

func newMetadataTransferTestTarget(t *testing.T) *sql.DB {
	t.Helper()
	dsn := pgtest.NewDatabase(t)
	secret := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(secret, []byte(dsn), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(PostgresDSNFileEnv, secret)
	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("open isolated test database")
	}
	t.Cleanup(func() { closeDB(t, admin) })
	return admin
}

func migrateMetadataTransferError(t *testing.T, dataDir string, dryRun bool) error {
	t.Helper()
	_, err := MigrateSQLiteToPostgres(t.Context(), dataDir, dryRun)
	return err
}

func readMetadataTransferFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func assertTransferPathAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %s absent, stat error %v", filepath.Base(path), err)
	}
}

func assertPristineMetadataTransferSource(t *testing.T, dataDir string, original []byte) {
	t.Helper()
	assertTransferPathAbsent(t, filepath.Join(dataDir, _metadataMarkerName))
	assertTransferPathAbsent(t, filepath.Join(dataDir, _sqliteTransferBackupName))
	if got := readMetadataTransferFile(t, filepath.Join(dataDir, _databaseName)); !bytes.Equal(got, original) {
		t.Fatal("migration changed source database")
	}
}

func assertMetadataTransferNoSchema(t *testing.T, pg *sql.DB) {
	t.Helper()
	if postgresSchemaTestScalar[bool](t, pg, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_namespace WHERE nspname = 'filecloud')`) {
		t.Fatal("migration left a PostgreSQL schema")
	}
}

func assertMetadataTransferSQLiteOpens(t *testing.T, dataDir string) {
	t.Helper()
	store, err := OpenForServe(t.Context(), dataDir)
	if err != nil {
		t.Fatalf("SQLite failed to open: %v", err)
	}
	defer closeAccountStore(t, store)
	if store.backend != _metadataSQLite {
		t.Fatalf("backend = %s, want SQLite", store.backend)
	}
}

func metadataTransferIntegrityReport(t *testing.T, dataDir string) IntegrityReport {
	t.Helper()
	checker, err := OpenIntegrityChecker(t.Context(), dataDir)
	if err != nil {
		t.Fatal(err)
	}
	report, err := checker.Check(t.Context())
	if err := checker.Close(); err != nil {
		t.Fatal(err)
	}
	if err != nil || report.Libraries != 1 || report.Objects == 0 || len(report.Issues) != 0 {
		t.Fatalf("object integrity = %+v %v", report, err)
	}
	return report
}
