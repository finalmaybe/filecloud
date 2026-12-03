package storage

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/mingming-cn/filecloud/internal/testutil/pgtest"
)

func TestParsePostgresConfigEnforcesTLSAndSessionDefaults(t *testing.T) {
	for _, name := range []string{"PGSSLMODE", "PGSSLROOTCERT", "PGSERVICE"} {
		t.Setenv(name, "")
	}
	for _, mode := range []string{"disable", "allow", "prefer", "require", "verify-ca"} {
		dsn := "host=postgres.example database=filecloud password=password-canary sslmode=" + mode
		if _, err := parsePostgresConfig(dsn, false, MetadataOptions{}); err == nil || !strings.Contains(err.Error(), "verify-full") || strings.Contains(err.Error(), "password-canary") {
			t.Errorf("parse with sslmode=%s: %v", mode, err)
		}
	}
	config, err := parsePostgresConfig("host=postgres.example dbname=filecloud sslmode=verify-full connect_timeout=600 search_path=public default_transaction_read_only=off options='-c default_transaction_read_only=off'", true, MetadataOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if config.TLSConfig == nil || config.TLSConfig.InsecureSkipVerify || config.TLSConfig.ServerName != "postgres.example" || config.ConnectTimeout > _postgresConnectTimeout {
		t.Fatal("verify-full connection does not enforce TLS host validation and bounded connect timeout")
	}
	if params := config.RuntimeParams; params["search_path"] != "filecloud, pg_temp" || params["default_transaction_read_only"] != "on" || params["default_transaction_isolation"] != "read committed" || params["options"] != "" {
		t.Errorf("connection defaults were overridden: %+v", params)
	}
	config, err = parsePostgresConfig("host=/filecloud-pg-socket dbname=filecloud sslmode=disable", false, MetadataOptions{})
	if err != nil || config.TLSConfig != nil || config.RuntimeParams["default_transaction_read_only"] != "off" {
		t.Errorf("Unix socket configuration: %v", err)
	}
	if _, err := parsePostgresConfig("host=/filecloud-pg-socket,postgres.example dbname=filecloud sslmode=disable", false, MetadataOptions{}); err == nil {
		t.Error("Unix socket allowed an unverified TCP fallback")
	}
}

func TestParsePostgresConfigNoTLSOverridesAllTargets(t *testing.T) {
	t.Setenv("PGSERVICE", "")
	t.Setenv("PGSSLMODE", "verify-full")
	t.Setenv("PGSSLROOTCERT", filepath.Join(t.TempDir(), "missing-ca"))
	t.Setenv("PGSSLNEGOTIATION", "direct")
	t.Setenv("PGPASSWORD", "")
	t.Setenv("PGPASSFILE", filepath.Join(t.TempDir(), "missing-passfile"))
	t.Setenv("PGPORT", "5432")
	type endpoint struct {
		host string
		port uint16
	}
	for _, tc := range []struct {
		name, dsn, database, password string
		targets                       []endpoint
	}{
		{
			name: "multiline keywords",
			dsn: `host=db.example,backup.example port=5434,5435
				dbname = 'forum data' user=operator password='p sslmode=allow \' \\ #?'
				sslmode = prefer sslrootcert = '/no such CA' sslmode=verify-full
				sslnegotiation=direct sslcert=/missing-cert sslkey=/missing-key`,
			database: "forum data", password: `p sslmode=allow ' \ #?`,
			targets: []endpoint{{"db.example", 5434}, {"backup.example", 5435}},
		},
		{
			name:     "URL authority and query options",
			dsn:      "postgresql://operator:p%3F%40%2B%23@db.example:5434,backup.example:5435/forum%20data?sslmode=verify-full&sslmode=allow&sslrootcert=system&sslnegotiation=direct#fragment",
			database: "forum data", password: "p?@+#",
			targets: []endpoint{{"db.example", 5434}, {"backup.example", 5435}},
		},
		{
			name:     "URL query host and mixed socket fallback",
			dsn:      "postgres:///fallback?host=db.example%2C%2Fpgsocket&user=operator&password=a%2Bb+c&sslmode=prefer",
			database: "fallback", password: "a+b c",
			targets: []endpoint{{"db.example", 5432}, {"/pgsocket", 5432}},
		},
		{
			name:     "URL without query",
			dsn:      "postgres://operator:pw@[2001:db8::1]:5434/fallback#fragment",
			database: "fallback", password: "pw",
			targets: []endpoint{{"2001:db8::1", 5434}},
		},
		{
			name:     "keyword immediately after quoted value",
			dsn:      `sslmode='verify-full'host=db.example user='operator'password=secret dbname=test`,
			database: "test", password: "secret",
			targets: []endpoint{{"db.example", 5432}},
		},
		{
			name:     "terminal empty keyword value",
			dsn:      "host=db.example user=operator dbname=test password=",
			database: "test",
			targets:  []endpoint{{"db.example", 5432}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config, err := parsePostgresConfig(tc.dsn, true, MetadataOptions{PostgresNoTLS: true})
			if err != nil {
				t.Fatal(err)
			}
			if config.User != "operator" || config.Database != tc.database || config.Password != tc.password || config.SSLNegotiation != "" {
				t.Fatal("original credentials/database were not preserved or TLS negotiation was not disabled")
			}
			if config.RuntimeParams["default_transaction_read_only"] != "on" || config.RuntimeParams["search_path"] != "filecloud, pg_temp" {
				t.Fatal("explicit no-TLS changed forced session defaults")
			}
			targets := append([]*pgconn.FallbackConfig{{Host: config.Host, Port: config.Port, TLSConfig: config.TLSConfig}}, config.Fallbacks...)
			if len(targets) != len(tc.targets) {
				t.Fatalf("got %d connection targets, want %d", len(targets), len(tc.targets))
			}
			for i, target := range targets {
				if (endpoint{target.Host, target.Port}) != tc.targets[i] || target.TLSConfig != nil {
					t.Errorf("target %d: got %s:%d (TLS enabled: %t), want %+v without TLS", i, target.Host, target.Port, target.TLSConfig != nil, tc.targets[i])
				}
			}
		})
	}
}

func TestParsePostgresConfigNoTLSOverridesServiceTLSBeforeParse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pg_service.conf")
	t.Setenv("PGSERVICEFILE", path)
	t.Setenv("PGSERVICE", "fixture")
	t.Setenv("PGSSLROOTCERT", "")
	if err := os.WriteFile(path, []byte(`[fixture]
host=db.example
port=5433
user=operator
sslmode=verify-full
sslrootcert=/missing-ca
sslnegotiation=direct
channel_binding=require
`), 0o600); err != nil {
		t.Fatal(err)
	}
	dsn := "dbname=filecloud"
	config, err := parsePostgresConfig(dsn, false, MetadataOptions{PostgresNoTLS: true})
	if err != nil {
		t.Fatal(err)
	}
	if config.Host != "db.example" || config.Port != 5433 || config.User != "operator" || config.TLSConfig != nil || config.SSLNegotiation != "" || config.ChannelBinding != "require" {
		t.Fatal("explicit no-TLS did not preserve service target/authentication or disable TLS")
	}
	if _, err := parsePostgresConfig(dsn, false, MetadataOptions{}); !errors.Is(err, errPostgresConfig) {
		t.Fatalf("default should still require the service's CA file: %v", err)
	}
}

func TestLoadPostgresConfigRedactsDSNErrors(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "dsn-file-canary")
	t.Setenv(PostgresDSNFileEnv, secret)
	assertRedacted := func(want string) {
		t.Helper()
		for _, noTLS := range []bool{false, true} {
			if _, err := loadPostgresConfig(false, MetadataOptions{PostgresNoTLS: noTLS}); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "canary") {
				t.Fatalf("load PostgreSQL configuration (no TLS: %t): %v, want %q without credentials", noTLS, err, want)
			}
		}
	}
	assertRedacted("readable regular file")
	for _, dsn := range []string{
		"postgres://user:password-canary@[:invalid-url",
		"host=postgres.example\npassword='secret-canary",
		"host=postgres.example port=port-canary password=secret-canary",
	} {
		if err := os.WriteFile(secret, []byte(dsn), 0o600); err != nil {
			t.Fatal(err)
		}
		assertRedacted("invalid PostgreSQL connection configuration")
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(secret, 0o644); err != nil {
			t.Fatal(err)
		}
		assertRedacted("must not grant group or other access")
	}
}

func TestPostgresMetadataLifecycle(t *testing.T) {
	dsn := pgtest.NewDatabase(t)
	ctx := t.Context()
	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("invalid lifecycle test database configuration")
	}
	t.Cleanup(func() { closeDB(t, admin) })
	if _, err := admin.Exec(`DO $$ BEGIN EXECUTE format('ALTER DATABASE %I SET synchronous_commit=off', current_database()); END $$`); err != nil {
		t.Fatal(err)
	}

	secret := filepath.Join(t.TempDir(), "dsn-file-canary")
	t.Setenv(PostgresDSNFileEnv, secret)
	writeDSN := func(value string) {
		t.Helper()
		if err := os.WriteFile(secret, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeDSN(dsn)
	readyDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(readyDir, _lockName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeMetadataMarker(readyDir, metadataMarker{Backend: _metadataPostgres, StoreID: newStoreID(), State: _postgresReady}); err != nil {
		t.Fatal(err)
	}
	assertMetadataNonInitError(t, readyDir, "not initialized")
	if err := Init(ctx, readyDir); err == nil || !strings.Contains(err.Error(), "not initialized") {
		t.Fatalf("init would adopt an empty database with a ready marker: %v", err)
	}

	dataDir := t.TempDir()
	writeDSN("host=/invalid-socket-canary user=user-canary password=password-canary dbname=database-canary")
	if err := InitWithBackend(ctx, dataDir, "postgres"); err == nil || strings.Contains(err.Error(), "canary") {
		t.Fatalf("unavailable PostgreSQL init: %v", err)
	}
	pending, sqliteExists, err := identifyMetadata(dataDir)
	if err != nil || sqliteExists || pending == nil || pending.State != _postgresPending {
		t.Fatalf("unexpected marker after failed init: %+v, SQLite=%v, error=%v", pending, sqliteExists, err)
	}
	assertMetadataNonInitError(t, dataDir, "initialization is pending")
	if err := InitWithBackend(ctx, dataDir, "sqlite"); err == nil || !strings.Contains(err.Error(), "conflicts") {
		t.Fatalf("init would overwrite a pending PostgreSQL backend: %v", err)
	}

	writeDSN(dsn)
	if err := Init(ctx, dataDir); err != nil {
		t.Fatalf("resume pending init: %v", err)
	}
	ready, sqliteExists, err := identifyMetadata(dataDir)
	if err != nil || sqliteExists || ready == nil || ready.State != _postgresReady || ready.StoreID != pending.StoreID {
		t.Fatalf("unexpected marker after init: %+v, SQLite=%v, error=%v", ready, sqliteExists, err)
	}
	if err := writeMetadataMarker(dataDir, *pending); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.ExecContext(ctx, `UPDATE filecloud.schema_migrations SET applied_at='original' WHERE version=1`); err != nil {
		t.Fatal(err)
	}
	if err := Init(ctx, dataDir); err != nil {
		t.Fatalf("resume after PostgreSQL was committed: %v", err)
	}
	var appliedAt string
	if err := admin.QueryRowContext(ctx, `SELECT applied_at FROM filecloud.schema_migrations WHERE version=1`).Scan(&appliedAt); err != nil || appliedAt != "original" {
		t.Fatalf("resumed init rewrote committed migration record: %q %v", appliedAt, err)
	}
	assertMetadataNonInitError(t, readyDir, "identity does not match")
	if err := Init(ctx, readyDir); err == nil || !strings.Contains(err.Error(), "identity does not match") {
		t.Fatalf("init would adopt an existing database with a different ID: %v", err)
	}

	store, err := OpenForServe(ctx, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if store != nil {
			store.Close()
		}
	})
	if err := store.CheckReady(ctx); err != nil {
		t.Fatal(err)
	}
	var syncCommit string
	if err := store.DB().QueryRowContext(ctx, `SHOW synchronous_commit`).Scan(&syncCommit); err != nil || syncCommit != "on" {
		t.Fatalf("write-pool synchronous_commit = %q, error %v", syncCommit, err)
	}
	engine, version, stats, err := store.DatabaseInfo(ctx)
	if err != nil || engine != "PostgreSQL" || version == "" || stats.MaxOpenConnections != _postgresMaxOpenConns || stats.OpenConnections != 1 || store.OwnershipLost() == nil {
		t.Fatalf("incorrect PostgreSQL database info: %q %q %+v %v", engine, version, stats, err)
	}
	if err := writeMetadataMarker(readyDir, *ready); err != nil {
		t.Fatal(err)
	}
	assertMetadataNonInitError(t, readyDir, "database is locked by another process")

	_, err = store.DB().ExecContext(ctx, `DO $$ BEGIN RAISE unique_violation USING MESSAGE='message-canary', DETAIL='detail-canary', HINT='hint-canary', CONSTRAINT='test_constraint'; END $$`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" || pgErr.ConstraintName != "test_constraint" || strings.Contains(fmt.Sprintf("%+v", err), "canary") || pgErr.Detail != "" || pgErr.Hint != "" {
		t.Fatalf("unsafe or unclassifiable PostgreSQL query error: %+v", err)
	}

	// Kill only the pinned lock session. The work connection remains available on the server.
	var terminated bool
	if err := admin.QueryRowContext(ctx, `SELECT pg_terminate_backend($1)`, store.ownership.pid).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("terminate PostgreSQL ownership session: %v %v", terminated, err)
	}
	select {
	case <-store.OwnershipLost():
	case <-time.After(8 * time.Second):
		t.Fatal("ownership loss was not detected without readiness polling")
	}
	if err := store.CheckReady(ctx); !errors.Is(err, errPostgresOwnershipLost) {
		t.Fatalf("ready after losing ownership: %v", err)
	}
	if err := store.DB().PingContext(ctx); !errors.Is(err, errPostgresOwnershipLost) {
		t.Fatalf("pool accepted work after losing ownership: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store = nil

	checker, err := OpenIntegrityChecker(ctx, dataDir)
	if err != nil {
		t.Fatalf("integrity refused to reacquire ownership after failed service closed: %v", err)
	}
	assertPostgresLifecycleIntegrityReadOnly(t, checker)

	gc, err := OpenGarbageCollector(ctx, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := gc.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = OpenForAdmin(ctx, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	lost := store.OwnershipLost()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store = nil
	select {
	case <-lost:
		t.Fatal("normal close signaled ownership loss")
	default:
	}
}

func assertPostgresLifecycleIntegrityReadOnly(t *testing.T, checker *IntegrityChecker) {
	t.Helper()
	defer func() {
		if err := checker.Close(); err != nil {
			t.Errorf("close integrity checker: %v", err)
		}
	}()
	ctx := t.Context()
	for range 2 {
		conn, err := checker.db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		var readOnly string
		if err := conn.QueryRowContext(ctx, `SHOW default_transaction_read_only`).Scan(&readOnly); err != nil || readOnly != "on" {
			t.Fatalf("integrity business connection is not read-only: %q %v", readOnly, err)
		}
		_, err = conn.ExecContext(ctx, `UPDATE filecloud.schema_migrations SET applied_at='must-not-commit'`)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "25006" {
			t.Fatalf("integrity business connection accepted write: %v", err)
		}
	}
}
