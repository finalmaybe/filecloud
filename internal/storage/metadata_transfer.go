package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const (
	_sqliteTransferVersion    = 14
	_sqliteTransferBackupName = "metadata.sqlite-backup.db"
)

// MigrateSQLiteToPostgres imports an offline SQLite v14 instance into an empty
// PostgreSQL database, retaining its SQLite file and reusing its content objects.
// A dry run returns per-table counts without changing either backend or layout.
func MigrateSQLiteToPostgres(ctx context.Context, dataDir string, dryRun bool) (map[string]int64, error) {
	return MigrateSQLiteToPostgresWithOptions(ctx, dataDir, dryRun, MetadataOptions{})
}

func MigrateSQLiteToPostgresWithOptions(ctx context.Context, dataDir string, dryRun bool, options MetadataOptions) (map[string]int64, error) {
	return migrateSQLiteToPostgres(ctx, dataDir, dryRun, options, (*sql.Tx).Commit)
}

func migrateSQLiteToPostgres(ctx context.Context, dataDir string, dryRun bool, options MetadataOptions, commit func(*sql.Tx) error) (_ map[string]int64, retErr error) {
	// SQLite file URIs require an absolute path when supplied with query parameters.
	dataDir, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("resolve migration data directory: %w", err)
	}
	lock, err := openDataLock(dataDir, false)
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, lock.Close()) }()
	if err := lock.exclusive(); err != nil {
		return nil, err
	}
	marker, hasSQLite, err := identifyMetadata(dataDir)
	if err != nil {
		return nil, err
	}
	if marker != nil || !hasSQLite {
		return nil, errors.New("metadata migration requires an initialized SQLite data directory")
	}
	sourceInfo, err := inspectTransferSource(dataDir)
	if err != nil {
		return nil, err
	}

	// The Filecloud directory lock keeps the file immutable for this operation.
	// A normal read-only SQLite connection can still create or write WAL sidecars.
	source, err := openSQLite(ctx, filepath.Join(dataDir, _databaseName), "ro", true)
	if err != nil {
		return nil, transferRowsDBError("open SQLite snapshot", "main", err)
	}
	defer source.Close()
	src, err := source.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, transferRowsDBError("begin SQLite snapshot", "main", err)
	}
	defer src.Rollback()
	if err := checkSQLiteSchema(ctx, src, metadataMigrations()[:_sqliteTransferVersion]); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("metadata migration requires complete SQLite schema v14; run init first only for an older supported schema")
	}
	var encoding string
	if err := src.QueryRowContext(ctx, `PRAGMA main.encoding`).Scan(&encoding); err != nil {
		return nil, transferRowsDBError("read SQLite encoding for", "main", err)
	}
	if encoding != "UTF-8" {
		return nil, errors.New("metadata migration requires UTF-8 SQLite encoding")
	}
	if err := checkTransferSourceTables(ctx, src); err != nil {
		return nil, err
	}

	config, err := loadPostgresConfig(dryRun, options)
	if err != nil {
		return nil, err
	}
	connectCtx, cancel := context.WithTimeout(ctx, _postgresStartupTimeout)
	destination, ownership, err := connectOwnedPostgres(connectCtx, config)
	cancel()
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, destination.Close(), ownership.close()) }()
	ownership.start()
	ctx, done := ownership.operationContext(ctx)
	defer done()

	dst, err := destination.BeginTx(ctx, &sql.TxOptions{ReadOnly: dryRun})
	if err != nil {
		return nil, fmt.Errorf("begin PostgreSQL metadata import: %w", err)
	}
	defer dst.Rollback()
	schema, err := inspectPostgresSchema(ctx, dst)
	if err != nil {
		return nil, err
	}
	if err := checkTransferDestination(ctx, dst, schema); err != nil {
		return nil, err
	}
	if dryRun {
		counts, err := transferSourceCounts(ctx, src)
		if err != nil {
			return nil, err
		}
		if err := ownership.check(ctx); err != nil {
			return nil, err
		}
		return transferCountReport(counts), nil
	}

	storeID := newStoreID()
	if err := initializePostgresSchema(ctx, dst, storeID, schema.missing); err != nil {
		return nil, err
	}
	if err := applyPostgresMigrations(ctx, dst, 0, []string{postgresSchemaP1}); err != nil {
		return nil, err
	}
	if err := checkTransferPostgresACLs(ctx, dst); err != nil {
		return nil, err
	}
	counts, err := copyTransferRows(ctx, src, dst)
	if err != nil {
		return nil, err
	}
	if err := errors.Join(src.Rollback(), source.Close()); err != nil {
		return nil, transferRowsDBError("close SQLite snapshot", "main", err)
	}
	if err := syncTransferSource(dataDir, sourceInfo); err != nil {
		return nil, err
	}
	if err := ownership.check(ctx); err != nil {
		return nil, err
	}
	if err := commit(dst); err != nil {
		// Never infer durability from a subsequent SELECT: an acknowledged COMMIT
		// with synchronous_commit=on is required to reach local activation.
		return nil, fmt.Errorf("PostgreSQL import commit not confirmed; SQLite remains active; inspect the target before retrying: %w", safePostgresError(err))
	}
	if err := postgresSchema(ctx, destination, storeID, false, false); err != nil {
		return nil, fmt.Errorf("PostgreSQL import committed but could not be rechecked; SQLite remains active: %w", err)
	}
	if err := lock.check(); err != nil {
		return nil, err
	}
	if err := ownership.check(ctx); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	marker = &metadataMarker{Backend: _metadataPostgres, StoreID: storeID, State: _postgresReady}
	if err := activatePostgresTransfer(dataDir, sourceInfo, *marker); err != nil {
		return nil, fmt.Errorf("PostgreSQL import committed; local activation failed: %w", err)
	}
	return transferCountReport(counts), nil
}

func transferCountReport(counts []transferTableCount) map[string]int64 {
	report := make(map[string]int64, len(counts))
	for _, count := range counts {
		report[count.Name] = count.Rows
	}
	return report
}

func checkTransferDestination(ctx context.Context, tx *sql.Tx, schema postgresSchemaState) error {
	if !schema.missing && !schema.empty {
		return errors.New("PostgreSQL migration target filecloud schema is not empty; use a new dedicated database, not an existing or previously imported store")
	}
	var unused, writable bool
	err := tx.QueryRowContext(ctx, `
		SELECT NOT EXISTS (
			SELECT 1 FROM pg_catalog.pg_namespace n
			WHERE n.nspname NOT IN ('filecloud', 'information_schema') AND n.nspname !~ '^pg_' AND (
				n.nspname <> 'public' OR EXISTS (
					SELECT 1 FROM pg_catalog.pg_depend d WHERE d.refclassid = 'pg_catalog.pg_namespace'::regclass
					AND d.refobjid = n.oid AND d.deptype = 'n'
				)
			)
		) AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_extension WHERE extname <> 'plpgsql')
		  AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_largeobject_metadata)
		  AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_event_trigger)
		  AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_publication),
		COALESCE((SELECT pg_catalog.has_schema_privilege(n.oid, 'USAGE') AND pg_catalog.has_schema_privilege(n.oid, 'CREATE')
			FROM pg_catalog.pg_namespace n WHERE n.nspname = 'filecloud'),
			pg_catalog.has_database_privilege(pg_catalog.current_database(), 'CREATE'))`).Scan(&unused, &writable)
	if err != nil {
		return fmt.Errorf("preflight PostgreSQL migration target: %w", err)
	}
	if !unused {
		return errors.New("PostgreSQL migration target is not an empty dedicated database")
	}
	if !writable {
		return errors.New("PostgreSQL migration role requires permission to create and use the filecloud schema")
	}
	return checkTransferPostgresACLs(ctx, tx)
}

// Before provisioning, check the migration role's default ACLs and any empty
// filecloud namespace. After provisioning, also check the effective relation
// ACLs before storing any business data.
func checkTransferPostgresACLs(ctx context.Context, tx *sql.Tx) error {
	var grantsPublic bool
	err := tx.QueryRowContext(ctx, `
		WITH metadata_schema AS (SELECT oid, nspacl FROM pg_catalog.pg_namespace WHERE nspname = 'filecloud')
		SELECT EXISTS (
			SELECT 1 FROM pg_catalog.pg_default_acl d
			CROSS JOIN LATERAL pg_catalog.aclexplode(d.defaclacl) a
			WHERE d.defaclrole = (SELECT oid FROM pg_catalog.pg_roles WHERE rolname = current_user) AND a.grantee = 0 AND (
				(d.defaclobjtype IN ('r', 'S') AND (d.defaclnamespace = 0 OR d.defaclnamespace IN (SELECT oid FROM metadata_schema)))
				OR (d.defaclobjtype = 'n' AND a.privilege_type = 'CREATE' AND NOT EXISTS (SELECT 1 FROM metadata_schema))
			)
			UNION ALL
			SELECT 1 FROM metadata_schema n CROSS JOIN LATERAL pg_catalog.aclexplode(n.nspacl) a
			WHERE a.grantee = 0 AND a.privilege_type = 'CREATE'
			UNION ALL
			SELECT 1 FROM metadata_schema n JOIN pg_catalog.pg_class c ON c.relnamespace = n.oid
			CROSS JOIN LATERAL pg_catalog.aclexplode(c.relacl) a WHERE a.grantee = 0
		)`).Scan(&grantsPublic)
	if err != nil {
		return fmt.Errorf("check PostgreSQL migration target ACLs: %w", err)
	}
	if grantsPublic {
		return errors.New("PostgreSQL migration target must not grant PUBLIC relation privileges or CREATE on the filecloud schema")
	}
	return nil
}

func inspectTransferSource(dataDir string) (os.FileInfo, error) {
	info, err := os.Lstat(filepath.Join(dataDir, _databaseName))
	if err != nil {
		return nil, fmt.Errorf("inspect SQLite migration source: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("SQLite migration source must be a regular metadata.db file, not a symlink")
	}
	for _, name := range []string{_databaseName + "-wal", _databaseName + "-shm", _databaseName + "-journal", _sqliteTransferBackupName} {
		if _, err := os.Lstat(filepath.Join(dataDir, name)); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return nil, fmt.Errorf("inspect SQLite migration source layout: %w", err)
			}
			if name == _sqliteTransferBackupName {
				return nil, errors.New("SQLite migration backup already exists; keep it safe and resolve the existing backup before retrying")
			}
			return nil, errors.New("SQLite migration source has journal or WAL sidecars; stop all writers, use SQLite to recover and checkpoint it, and do not delete sidecars manually")
		}
	}
	return info, nil
}

func verifyTransferSource(dataDir string, sourceInfo os.FileInfo) error {
	info, err := inspectTransferSource(dataDir)
	if err != nil {
		return err
	}
	if !os.SameFile(sourceInfo, info) || sourceInfo.Size() != info.Size() || !sourceInfo.ModTime().Equal(info.ModTime()) {
		return errors.New("SQLite migration source changed during import")
	}
	return nil
}

func syncTransferSource(dataDir string, sourceInfo os.FileInfo) error {
	if err := verifyTransferSource(dataDir, sourceInfo); err != nil {
		return err
	}
	// Windows requires a writable handle to flush an existing file. No bytes are changed.
	file, err := os.OpenFile(filepath.Join(dataDir, _databaseName), os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("open SQLite migration source for sync: %w", err)
	}
	if err := errors.Join(file.Sync(), file.Close(), syncDirectory(dataDir)); err != nil {
		return fmt.Errorf("sync SQLite migration source: %w", err)
	}
	return nil
}

// activatePostgresTransfer runs under both locks after a verified commit. A
// crash with both identifiers visible is intentionally rejected by lifecycle
// open; recovery must not reopen PostgreSQL using an unverified old import.
func activatePostgresTransfer(dataDir string, sourceInfo os.FileInfo, marker metadataMarker) error {
	if err := verifyTransferSource(dataDir, sourceInfo); err != nil {
		return err
	}
	markerPath := filepath.Join(dataDir, _metadataMarkerName)
	if _, err := os.Lstat(markerPath); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return fmt.Errorf("inspect metadata backend marker before activation: %w", err)
		}
		return errors.New("metadata backend marker already exists")
	}
	rollbackMarker := func(cause error) error {
		if err := os.Remove(markerPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return errors.Join(cause, fmt.Errorf("remove incomplete activation marker: %w", err))
		}
		if err := syncDirectory(dataDir); err != nil {
			return errors.Join(cause, fmt.Errorf("sync directory after reversing activation: %w", err))
		}
		return cause
	}
	if err := writeMetadataMarker(dataDir, marker); err != nil {
		return rollbackMarker(err)
	}
	// Both paths are in the locked data directory. The destination was checked
	// absent; from this rename onward the ready marker selects PostgreSQL.
	if err := os.Rename(filepath.Join(dataDir, _databaseName), filepath.Join(dataDir, _sqliteTransferBackupName)); err != nil {
		return rollbackMarker(fmt.Errorf("archive SQLite migration source: %w", err))
	}
	if err := syncDirectory(dataDir); err != nil {
		return fmt.Errorf("sync data directory after archiving SQLite; inspect the on-disk activation state before restarting: %w", err)
	}
	return nil
}
