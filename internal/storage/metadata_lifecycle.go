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
	_metadataSQLite   = "sqlite"
	_metadataPostgres = "postgres"
)

// MetadataOptions applies only to the current metadata operation, not the backend marker.
type MetadataOptions struct {
	PostgresNoTLS   bool    // Use unencrypted TCP for PostgreSQL instead of verified TLS.
	PostgresDSNFile *string // Override PostgresDSNFileEnv, including with an empty path.
}

type metadataOpenMode int

const (
	metadataInit metadataOpenMode = iota
	metadataServe
	metadataGC
	metadataIntegrity
)

type metadataHandle struct {
	backend   string
	db        *sql.DB
	lock      *dataLock
	ownership *postgresOwnership
}

func openMetadata(ctx context.Context, dataDir string, mode metadataOpenMode, requested string, migrations []migration, options MetadataOptions) (_ metadataHandle, retErr error) {
	if requested != "" && requested != _metadataSQLite && requested != _metadataPostgres {
		return metadataHandle{}, errors.New("invalid metadata backend: expected sqlite or postgres")
	}
	if mode == metadataInit {
		if err := os.MkdirAll(dataDir, 0o700); err != nil {
			return metadataHandle{}, fmt.Errorf("create data directory: %w", err)
		}
	}
	lock, err := openDataLock(dataDir, mode == metadataInit)
	if err != nil {
		return metadataHandle{}, err
	}
	opened := metadataHandle{lock: lock}
	defer func() {
		if retErr != nil {
			retErr = errors.Join(retErr, opened.close())
		}
	}()
	if err := lock.exclusive(); err != nil {
		return metadataHandle{}, err
	}

	marker, sqliteExists, err := identifyMetadata(dataDir)
	if err != nil {
		return metadataHandle{}, err
	}
	switch {
	case marker != nil:
		opened.backend = marker.Backend
	case sqliteExists:
		opened.backend = _metadataSQLite
	case mode != metadataInit:
		return metadataHandle{}, errors.New("data directory is not initialized")
	default:
		opened.backend = requested
		if opened.backend == "" {
			opened.backend = _metadataSQLite
		}
	}
	if requested != "" && opened.backend != requested {
		return metadataHandle{}, errors.New("requested metadata backend conflicts with the initialized data directory")
	}
	pending := marker != nil && marker.State == _postgresPending
	if pending && mode != metadataInit {
		return metadataHandle{}, errors.New("PostgreSQL metadata initialization is pending; rerun init")
	}
	if mode == metadataInit {
		if pending || (marker == nil && !sqliteExists) {
			if err := requireEmptyMetadataLayout(dataDir, pending); err != nil {
				return metadataHandle{}, err
			}
		}
		if err := os.Chmod(dataDir, 0o700); err != nil {
			return metadataHandle{}, fmt.Errorf("secure data directory: %w", err)
		}
		if err := os.Chmod(filepath.Join(dataDir, _lockName), 0o600); err != nil {
			return metadataHandle{}, fmt.Errorf("secure data-directory lock: %w", err)
		}
	}

	if opened.backend == _metadataPostgres {
		config, err := loadPostgresConfig(mode == metadataIntegrity, options)
		if err != nil {
			return metadataHandle{}, err
		}
		if marker == nil {
			if err := ensureLayout(dataDir, syncDirectory); err != nil {
				return metadataHandle{}, err
			}
			marker = &metadataMarker{Backend: _metadataPostgres, StoreID: newStoreID(), State: _postgresPending}
			if err := writeMetadataMarker(dataDir, *marker); err != nil {
				return metadataHandle{}, err
			}
			pending = true
		} else if pending {
			// A visible pending marker may follow an interrupted directory sync.
			if err := syncDirectory(dataDir); err != nil {
				return metadataHandle{}, fmt.Errorf("sync pending metadata marker: %w", err)
			}
		}
		opened.db, opened.ownership, err = openPostgres(ctx, config, marker.StoreID, pending, mode == metadataInit || mode == metadataServe)
		if err != nil {
			return metadataHandle{}, err
		}
		if mode == metadataInit || mode == metadataServe {
			if err := ensureLayout(dataDir, syncDirectory); err != nil {
				return metadataHandle{}, err
			}
		}
		if pending {
			marker.State = _postgresReady
			if err := writeMetadataMarker(dataDir, *marker); err != nil {
				return metadataHandle{}, err
			}
		}
		return opened, nil
	}

	if mode == metadataInit || mode == metadataServe {
		if err := ensureLayout(dataDir, syncDirectory); err != nil {
			return metadataHandle{}, err
		}
	}
	path := filepath.Join(dataDir, _databaseName)
	if mode == metadataInit && sqliteExists {
		if err := os.Chmod(path, 0o600); err != nil {
			return metadataHandle{}, fmt.Errorf("secure metadata database: %w", err)
		}
	}
	dbMode := "rw"
	if mode == metadataIntegrity {
		dbMode = "ro"
	} else if !sqliteExists {
		dbMode = "rwc" // only init may open without an existing database
	}
	opened.db, err = openSQLiteDB(ctx, path, dbMode)
	if err != nil {
		return metadataHandle{}, err
	}
	if mode == metadataInit && !sqliteExists {
		if err := os.Chmod(path, 0o600); err != nil {
			return metadataHandle{}, fmt.Errorf("secure metadata database: %w", err)
		}
	}
	if mode == metadataInit || mode == metadataServe {
		err = migrateWithEnvironment(ctx, opened.db, migrations, migrationEnvironment{objectsDir: filepath.Join(dataDir, _objectsName)})
	} else {
		err = checkSQLiteSchema(ctx, opened.db, migrations)
	}
	if err != nil {
		return metadataHandle{}, err
	}
	return opened, nil
}

func (m metadataHandle) close() error {
	var dbErr error
	if m.db != nil {
		dbErr = m.db.Close()
	}
	return errors.Join(dbErr, m.ownership.close(), m.lock.Close())
}

type sqliteSchemaReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func checkSQLiteSchema(ctx context.Context, db sqliteSchemaReader, migrations []migration) error {
	rows, err := db.QueryContext(ctx, "SELECT version FROM main.schema_migrations ORDER BY version")
	if err != nil {
		return fmt.Errorf("read metadata migration history: %w", err)
	}
	defer rows.Close()
	index := 0
	for rows.Next() {
		var version int
		if err := rows.Scan(&version); err != nil {
			return fmt.Errorf("scan metadata migration history: %w", err)
		}
		if index >= len(migrations) || version != migrations[index].version {
			return fmt.Errorf("metadata migration history has unexpected version %d", version)
		}
		index++
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate metadata migration history: %w", err)
	}
	if index != len(migrations) {
		return errors.New("metadata schema is not current; run init before maintenance")
	}
	return nil
}
