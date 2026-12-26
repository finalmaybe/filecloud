// Package storage manages the single-node data directory and metadata database.
package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

const (
	_databaseName      = "metadata.db"
	_lockName          = ".filecloud.lock"
	_objectsName       = "objects"
	_tmpName           = "tmp"
	_busyTimeoutMillis = 5000
)

func metadataMigrations() []migration {
	return []migration{
		{version: 1},
		{version: 2, statements: []string{
			`CREATE TABLE users (
				id TEXT PRIMARY KEY NOT NULL,
				username TEXT NOT NULL,
				username_key TEXT NOT NULL UNIQUE,
				password_hash TEXT NOT NULL,
				is_admin INTEGER NOT NULL DEFAULT 0 CHECK(is_admin IN (0, 1)),
				created_at TEXT NOT NULL,
				updated_at TEXT NOT NULL
			)`,
			`CREATE TABLE access_tokens (
				id INTEGER PRIMARY KEY NOT NULL,
				user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
				token_hash BLOB NOT NULL UNIQUE CHECK(length(token_hash) = 32),
				device_name TEXT NOT NULL,
				created_at TEXT NOT NULL,
				expires_at TEXT NOT NULL,
				revoked_at TEXT
			)`,
			`CREATE INDEX access_tokens_user_id ON access_tokens(user_id)`,
		}},
		{version: 3, statements: []string{
			`CREATE TABLE libraries (
				id TEXT NOT NULL,
				owner_user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
				name TEXT NOT NULL,
				name_key TEXT NOT NULL,
				head_commit_id TEXT,
				head_version INTEGER NOT NULL DEFAULT 0 CHECK(head_version >= 0),
				created_at TEXT NOT NULL,
				updated_at TEXT NOT NULL,
				PRIMARY KEY(owner_user_id, id),
				UNIQUE(owner_user_id, name_key)
			)`,
			`CREATE INDEX libraries_owner_page ON libraries(owner_user_id, created_at, id)`,
		}},
		{version: 4, statements: []string{
			`CREATE TABLE published_commits (
				owner_user_id TEXT NOT NULL,
				library_id TEXT NOT NULL,
				commit_id TEXT NOT NULL,
				PRIMARY KEY(owner_user_id, library_id, commit_id),
				FOREIGN KEY(owner_user_id, library_id)
					REFERENCES libraries(owner_user_id, id) ON DELETE CASCADE
			)`,
			`INSERT INTO published_commits(owner_user_id, library_id, commit_id)
			 SELECT owner_user_id, id, head_commit_id FROM libraries WHERE head_commit_id IS NOT NULL`,
		}},
		{version: 5, statements: []string{
			`CREATE TABLE upload_charges (
				id INTEGER PRIMARY KEY NOT NULL,
				user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
				accepted_at INTEGER NOT NULL,
				bytes INTEGER NOT NULL CHECK(bytes > 0)
			)`,
			`CREATE INDEX upload_charges_window ON upload_charges(user_id, accepted_at)`,
		}},
		{version: 6, statements: []string{
			`CREATE TABLE published_commit_roles (
				owner_user_id TEXT NOT NULL,
				library_id TEXT NOT NULL,
				commit_id TEXT NOT NULL,
				role TEXT NOT NULL CHECK(role IN ('mainline', 'merge-source')),
				mainline_commit_id TEXT NOT NULL,
				PRIMARY KEY(owner_user_id, library_id, commit_id),
				FOREIGN KEY(owner_user_id, library_id)
					REFERENCES libraries(owner_user_id, id) ON DELETE CASCADE
			)`,
			`CREATE INDEX published_commit_roles_mainline
				ON published_commit_roles(owner_user_id, library_id, mainline_commit_id, role, commit_id)`,
		}, apply: backfillPublishedCommitRoles},
		{version: 7, statements: []string{
			`CREATE TABLE deleted_file_versions (
				owner_user_id TEXT NOT NULL, library_id TEXT NOT NULL,
				path TEXT NOT NULL, commit_id TEXT NOT NULL,
				PRIMARY KEY(owner_user_id, library_id, path, commit_id),
				FOREIGN KEY(owner_user_id, library_id, commit_id)
					REFERENCES published_commits(owner_user_id, library_id, commit_id) ON DELETE CASCADE
			)`,
		}},
		{version: 8, statements: retentionMigration},
		{version: 9, statements: davMigration},
		{version: 10, statements: []string{
			`CREATE TABLE server_settings (
				id INTEGER PRIMARY KEY CHECK(id = 1),
				webdav_enabled INTEGER NOT NULL DEFAULT 0 CHECK(webdav_enabled IN (0, 1))
			)`,
			`INSERT INTO server_settings(id) VALUES (1)`,
		}},
		{version: 11, statements: []string{
			`ALTER TABLE server_settings ADD COLUMN history_global_capacity INTEGER NOT NULL DEFAULT 50
				CHECK(typeof(history_global_capacity) = 'integer' AND history_global_capacity BETWEEN 1 AND 1000)`,
			`ALTER TABLE server_settings ADD COLUMN history_user_capacity INTEGER NOT NULL DEFAULT 20
				CHECK(typeof(history_user_capacity) = 'integer' AND history_user_capacity BETWEEN 1 AND 1000)`,
		}},
		{version: 12, statements: []string{
			`ALTER TABLE users ADD COLUMN web_language_preference TEXT NOT NULL DEFAULT 'auto'
				CHECK(web_language_preference IN ('auto', 'zh', 'en'))`,
		}},
		{version: 13, statements: []string{
			`ALTER TABLE users ADD COLUMN web_avatar_png BLOB
				CHECK(web_avatar_png IS NULL OR (typeof(web_avatar_png) = 'blob' AND length(web_avatar_png) > 0))`,
		}},
		{version: 14, statements: totpMigration},
		{version: 15, statements: workspaceMigration},
		{version: 16, statements: appearanceMigration},
		{version: 17, statements: photoMigration},
		{version: 18, statements: indexMigration},
	}
}

// Store is an open metadata database protected by the data-directory lock.
type Store struct {
	backend                string
	ownership              *postgresOwnership
	db                     *sql.DB
	objectsDir             string
	lock                   *dataLock
	gcActivity             gcActivities
	headChanges            headChangeWaiters
	indexWake              chan struct{}
	objectLocksMu          sync.Mutex
	objectLocks            map[string]*objectPublication
	objectLockQueued       func(string)
	objectPublicationFault func(string) error
	syncObjectDirectory    func(string) error
	uploadMu               sync.Mutex
	upload                 uploadState
}

// Init creates a usable data directory and applies all metadata migrations.
func Init(ctx context.Context, dataDir string) error {
	return InitWithBackend(ctx, dataDir, "")
}

// InitWithBackend initializes or migrates the selected backend. An empty backend
// reuses the existing layout, or selects SQLite for a new data directory.
func InitWithBackend(ctx context.Context, dataDir, backend string) error {
	return InitWithOptions(ctx, dataDir, backend, MetadataOptions{})
}

func InitWithOptions(ctx context.Context, dataDir, backend string, options MetadataOptions) error {
	opened, err := openMetadata(ctx, dataDir, metadataInit, backend, metadataMigrations(), options)
	if err != nil {
		return err
	}
	return opened.close()
}

// OpenForServe migrates an initialized data directory and retains its lock.
func OpenForServe(ctx context.Context, dataDir string) (*Store, error) {
	return OpenForServeWithOptions(ctx, dataDir, MetadataOptions{})
}

func OpenForServeWithOptions(ctx context.Context, dataDir string, options MetadataOptions) (*Store, error) {
	return openForServe(ctx, dataDir, metadataMigrations(), options)
}

// OpenForAdmin opens an initialized data directory for local user management.
func OpenForAdmin(ctx context.Context, dataDir string) (*Store, error) {
	return OpenForAdminWithOptions(ctx, dataDir, MetadataOptions{})
}

func OpenForAdminWithOptions(ctx context.Context, dataDir string, options MetadataOptions) (*Store, error) {
	return openForServe(ctx, dataDir, metadataMigrations(), options)
}

func openForServe(ctx context.Context, dataDir string, migrations []migration, options MetadataOptions) (*Store, error) {
	opened, err := openMetadata(ctx, dataDir, metadataServe, "", migrations, options)
	if err != nil {
		return nil, err
	}
	// Online GC coordinates with requests in this process. Keep exclusive ownership
	// of the directory until Close, including while the scheduler is disabled.
	return &Store{
		backend:             opened.backend,
		ownership:           opened.ownership,
		db:                  opened.db,
		objectsDir:          filepath.Join(dataDir, _objectsName),
		indexWake:           make(chan struct{}, 1),
		lock:                opened.lock,
		objectLocks:         make(map[string]*objectPublication),
		syncObjectDirectory: syncDirectory,
		upload: uploadState{
			config: DefaultUploadConfig(),
			users:  make(map[string]int),
		},
	}, nil
}

// OwnershipLost closes when the PostgreSQL ownership session fails. For SQLite
// it returns nil; normal Store closure does not signal ownership loss.
func (s *Store) OwnershipLost() <-chan struct{} {
	if s.ownership == nil {
		return nil
	}
	return s.ownership.lost.Done()
}

// DatabaseInfo reports the metadata engine, server version and work-pool statistics.
func (s *Store) DatabaseInfo(ctx context.Context) (engine, version string, stats sql.DBStats, err error) {
	query := "SELECT sqlite_version()"
	engine = "SQLite"
	if s.backend == _metadataPostgres {
		query = "SHOW server_version"
		engine = "PostgreSQL"
	}
	if err := s.db.QueryRowContext(ctx, query).Scan(&version); err != nil {
		return engine, "", s.db.Stats(), fmt.Errorf("read metadata database version: %w", err)
	}
	return engine, version, s.db.Stats(), nil
}

// DB returns the metadata database used by readiness checks.
func (s *Store) DB() *sql.DB {
	return s.db
}

// ObjectsDir returns the local object directory.
func (s *Store) ObjectsDir() string {
	return s.objectsDir
}

// DiskCapacity reports available and total bytes on the object store's filesystem.
func (s *Store) DiskCapacity() (free, total uint64, err error) {
	return diskUsage(s.objectsDir)
}

// CheckReady verifies metadata access, object storage writes, and the held data-directory lock.
func (s *Store) CheckReady(ctx context.Context) error {
	if err := s.lock.check(); err != nil {
		return fmt.Errorf("check data-directory lock: %w", err)
	}
	if s.ownership != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, _postgresOwnershipTimeout)
		defer cancel()
		if err := s.ownership.check(ctx); err != nil {
			return err
		}
	}
	var version int
	if err := s.db.QueryRowContext(ctx,
		"SELECT version FROM schema_migrations ORDER BY version DESC LIMIT 1").Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	probe, err := os.CreateTemp(s.objectsDir, ".ready-*")
	if err != nil {
		return fmt.Errorf("create object storage probe: %w", err)
	}
	name := probe.Name()
	if err := probe.Close(); err != nil {
		return errors.Join(fmt.Errorf("close object storage probe: %w", err), removeReadyProbe(name))
	}
	if err := removeReadyProbe(name); err != nil {
		return err
	}
	return s.ownership.checkAlive()
}

func removeReadyProbe(name string) error {
	if err := os.Remove(name); err != nil {
		return fmt.Errorf("remove object storage probe: %w", err)
	}
	return nil
}

// Close closes the metadata database and releases the data-directory lock.
func (s *Store) Close() error {
	return (metadataHandle{db: s.db, ownership: s.ownership, lock: s.lock}).close()
}

func ensureLayout(dataDir string, syncDir func(string) error) error {
	for _, name := range []string{_objectsName, _tmpName} {
		path := filepath.Join(dataDir, name)
		if err := os.MkdirAll(path, 0o700); err != nil {
			return fmt.Errorf("create %s directory: %w", name, err)
		}
		if err := os.Chmod(path, 0o700); err != nil {
			return fmt.Errorf("secure %s directory: %w", name, err)
		}
	}
	if err := syncDir(dataDir); err != nil {
		return fmt.Errorf("sync data directory layout: %w", err)
	}
	return nil
}

func openDB(path string) (*sql.DB, error) { return openSQLiteDB(context.Background(), path, "rwc") }

func openSQLiteDB(ctx context.Context, path, mode string) (*sql.DB, error) {
	return openSQLite(ctx, path, mode, false)
}

func openSQLite(ctx context.Context, path, mode string, immutable bool) (*sql.DB, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve SQLite path: %w", err)
	}
	u := &url.URL{Scheme: "file", Path: sqliteURLPath(absolute)}
	query := u.Query()
	query.Set("mode", mode)
	query.Add("_pragma", "foreign_keys(1)")
	query.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", _busyTimeoutMillis))
	if immutable {
		query.Set("immutable", "1")
		query.Add("_pragma", "temp_store(MEMORY)")
	}
	u.RawQuery = query.Encode()

	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, fmt.Errorf("open metadata database: %w", err)
	}
	if mode == "ro" {
		db.SetMaxOpenConns(1)
	} else {
		db.SetMaxOpenConns(4)
	}
	if err := db.PingContext(ctx); err != nil {
		return nil, errors.Join(fmt.Errorf("ping metadata database: %w", err), db.Close())
	}
	return db, nil
}

func sqliteURLPath(path string) string {
	value := filepath.ToSlash(path)
	if filepath.VolumeName(path) != "" && !strings.HasPrefix(value, "/") {
		return "/" + value
	}
	return value
}

type migration struct {
	version    int
	statements []string
	apply      func(context.Context, *sql.Tx, migrationEnvironment) error
}

type migrationEnvironment struct {
	objectsDir string
}

func migrate(ctx context.Context, db *sql.DB, migrations []migration) error {
	return migrateWithEnvironment(ctx, db, migrations, migrationEnvironment{})
}

func migrateWithEnvironment(ctx context.Context, db *sql.DB, migrations []migration, environment migrationEnvironment) (retErr error) {
	latest := 0
	for _, migration := range migrations {
		if migration.version <= latest {
			return errors.New("metadata migrations are not strictly ordered")
		}
		latest = migration.version
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin metadata migration: %w", err)
	}
	defer func() {
		if retErr == nil {
			return
		}
		if rollbackErr := tx.Rollback(); !errors.Is(rollbackErr, sql.ErrTxDone) {
			retErr = errors.Join(retErr, rollbackErr)
		}
	}()

	var migrationTableExists bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM sqlite_schema
			WHERE type = 'table' AND name = 'schema_migrations'
		)`).Scan(&migrationTableExists); err != nil {
		return fmt.Errorf("inspect metadata migration table: %w", err)
	}
	if migrationTableExists {
		var newest int
		if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&newest); err != nil {
			return fmt.Errorf("read newest metadata migration: %w", err)
		}
		if newest > latest {
			return fmt.Errorf("metadata schema version %d is newer than supported version %d", newest, latest)
		}
	} else if _, err := tx.ExecContext(ctx, `
		CREATE TABLE schema_migrations (
			version INTEGER PRIMARY KEY NOT NULL,
			applied_at TEXT NOT NULL
		)`); err != nil {
		return fmt.Errorf("create migration table: %w", err)
	}

	rows, err := tx.QueryContext(ctx, "SELECT version FROM schema_migrations ORDER BY version")
	if err != nil {
		return fmt.Errorf("read metadata migration history: %w", err)
	}
	var current int
	index := 0
	for rows.Next() {
		var version int
		if err := rows.Scan(&version); err != nil {
			return errors.Join(fmt.Errorf("scan metadata migration history: %w", err), rows.Close())
		}
		if index >= len(migrations) || version != migrations[index].version {
			return errors.Join(fmt.Errorf("metadata migration history has unexpected version %d", version), rows.Close())
		}
		current = version
		index++
	}
	if err := rows.Err(); err != nil {
		return errors.Join(fmt.Errorf("iterate metadata migration history: %w", err), rows.Close())
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close metadata migration history: %w", err)
	}
	for _, migration := range migrations {
		if migration.version <= current {
			continue
		}
		for _, statement := range migration.statements {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("apply metadata migration %d: %w", migration.version, err)
			}
		}
		if migration.apply != nil {
			if err := migration.apply(ctx, tx, environment); err != nil {
				return fmt.Errorf("apply metadata migration %d callback: %w", migration.version, err)
			}
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO schema_migrations(version, applied_at) VALUES (?, ?)",
			migration.version, time.Now().UTC().Format(time.RFC3339)); err != nil {
			return fmt.Errorf("record metadata migration %d: %w", migration.version, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit metadata migration: %w", err)
	}
	return nil
}
