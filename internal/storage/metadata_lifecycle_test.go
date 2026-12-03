package storage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMetadataLifecycleDoesNotInitializeOutsideInit(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, _lockName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	assertMetadataNonInitError(t, dataDir, "not initialized")
	for _, name := range []string{_databaseName, _metadataMarkerName, _objectsName} {
		if _, err := os.Lstat(filepath.Join(dataDir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s exists after an uninitialized open: %v", name, err)
		}
	}
}

func TestMetadataLifecyclePreservesLegacySQLiteAndRejectsConflicts(t *testing.T) {
	ctx := t.Context()
	dataDir := t.TempDir()
	t.Setenv(PostgresDSNFileEnv, filepath.Join(dataDir, "absent-secret"))
	if err := InitWithBackend(ctx, dataDir, ""); err != nil {
		t.Fatal(err)
	}
	store, err := OpenForServe(ctx, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	engine, version, stats, err := store.DatabaseInfo(ctx)
	if err != nil || engine != "SQLite" || version == "" || stats.MaxOpenConnections != 4 || store.OwnershipLost() != nil {
		t.Errorf("unexpected SQLite database info: %q %q %+v %v", engine, version, stats, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := InitWithBackend(ctx, dataDir, "postgres"); err == nil || !strings.Contains(err.Error(), "conflicts") {
		t.Fatalf("explicit postgres over SQLite: %v", err)
	}
	if err := writeMetadataMarker(dataDir, metadataMarker{Backend: _metadataPostgres, StoreID: newStoreID(), State: _postgresReady}); err != nil {
		t.Fatal(err)
	}
	assertMetadataNonInitError(t, dataDir, "both")
	if err := Init(ctx, dataDir); err == nil || !strings.Contains(err.Error(), "both") {
		t.Fatalf("init with both backend markers: %v", err)
	}
}

func TestMetadataLifecycleRejectsUnrecognizedObjects(t *testing.T) {
	dataDir := t.TempDir()
	objectsDir := filepath.Join(dataDir, _objectsName)
	if err := os.Mkdir(objectsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	unrecognized := filepath.Join(objectsDir, "unrecognized")
	if err := os.WriteFile(unrecognized, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, backend := range []string{"", "postgres"} {
		if err := InitWithBackend(t.Context(), dataDir, backend); err == nil || !strings.Contains(err.Error(), "non-empty") {
			t.Fatalf("init with unrecognized objects (%s): %v", backend, err)
		}
	}
	if data, err := os.ReadFile(unrecognized); err != nil || string(data) != "keep" {
		t.Fatalf("unrecognized object changed: %q %v", data, err)
	}
}

func TestMetadataLifecycleSQLiteMaintenanceDoesNotMigrate(t *testing.T) {
	ctx := t.Context()
	dataDir := t.TempDir()
	migrations := metadataMigrations()
	opened, err := openMetadata(ctx, dataDir, metadataInit, _metadataSQLite, migrations[:len(migrations)-1], MetadataOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := opened.close(); err != nil {
		t.Fatal(err)
	}
	if gc, err := OpenGarbageCollector(ctx, dataDir); err == nil || !strings.Contains(err.Error(), "not current") {
		if gc != nil {
			gc.Close()
		}
		t.Fatalf("gc over previous schema: %v", err)
	}
	if checker, err := OpenIntegrityChecker(ctx, dataDir); err == nil || !strings.Contains(err.Error(), "not current") {
		if checker != nil {
			checker.Close()
		}
		t.Fatalf("integrity check over previous schema: %v", err)
	}
	db, err := openSQLiteDB(ctx, filepath.Join(dataDir, _databaseName), "ro")
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB(t, db)
	var version int
	if err := db.QueryRowContext(ctx, "SELECT max(version) FROM schema_migrations").Scan(&version); err != nil || version != len(migrations)-1 {
		t.Fatalf("maintenance schema version = %d: %v", version, err)
	}
}

func assertMetadataNonInitError(t *testing.T, dataDir, want string) {
	t.Helper()
	ctx := t.Context()
	for _, open := range []func() (interface{ Close() error }, error){
		func() (interface{ Close() error }, error) { return OpenForServe(ctx, dataDir) },
		func() (interface{ Close() error }, error) { return OpenForAdmin(ctx, dataDir) },
		func() (interface{ Close() error }, error) { return OpenGarbageCollector(ctx, dataDir) },
		func() (interface{ Close() error }, error) { return OpenIntegrityChecker(ctx, dataDir) },
	} {
		opened, err := open()
		if err == nil {
			opened.Close()
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("open error = %v, want %q", err, want)
		}
	}
}
