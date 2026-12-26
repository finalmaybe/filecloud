package storage

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"time"
)

//go:embed postgres_schema_p1.sql
var postgresSchemaP1 string

func postgresMigrations() []string {
	// The new tables use the same bytewise text ordering as the SQLite transfer source.
	migrations := []string{postgresSchemaP1}
	for _, statements := range [][]string{workspaceMigration, appearanceMigration, photoMigration, indexMigration} {
		ddl := strings.ReplaceAll(strings.Join(statements, ";\n"), " TEXT ", ` TEXT COLLATE pg_catalog."C" `)
		migrations = append(migrations, `SET LOCAL search_path = filecloud, pg_temp; `+ddl)
	}
	return migrations
}

// postgresSchema runs while the caller holds the database lifecycle lock.
// Only a pending initialization may create the schema history and identity.
func postgresSchema(ctx context.Context, db *sql.DB, storeID string, initialize, migrate bool) error {
	// The position in this list defines the version, starting with P1.
	return migratePostgresSchema(ctx, db, storeID, initialize, migrate, postgresMigrations())
}

func migratePostgresSchema(ctx context.Context, db *sql.DB, storeID string, initialize, migrate bool, migrations []string) error {
	if storeID == "" {
		return errors.New("PostgreSQL store ID is missing")
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: !migrate})
	if err != nil {
		return fmt.Errorf("begin PostgreSQL schema check: %w", err)
	}
	defer tx.Rollback()

	schema, err := inspectPostgresSchema(ctx, tx)
	if err != nil {
		return err
	}

	var current int
	if schema.missing || schema.empty {
		if !initialize || !migrate {
			return errors.New("PostgreSQL metadata schema is not initialized")
		}
		if err := initializePostgresSchema(ctx, tx, storeID, schema.missing); err != nil {
			return err
		}
	} else {
		if !schema.hasIdentity || !schema.hasHistory {
			return errors.New("PostgreSQL metadata schema is not empty and lacks store identity or migration history")
		}
		var databaseStoreID string
		err := tx.QueryRowContext(ctx, `
			SELECT store_id FROM filecloud.store_identity
			WHERE id = 1 AND (SELECT count(*) FROM filecloud.store_identity) = 1`).Scan(&databaseStoreID)
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("PostgreSQL metadata schema has no valid store identity")
		}
		if err != nil {
			return fmt.Errorf("read PostgreSQL store identity: %w", err)
		}
		if databaseStoreID != storeID {
			return errors.New("PostgreSQL store identity does not match the data directory")
		}
		current, err = readPostgresSchemaVersion(ctx, tx, len(migrations))
		if err != nil {
			return err
		}
		if !migrate && current != len(migrations) {
			return fmt.Errorf("PostgreSQL metadata schema version %d requires migration to %d", current, len(migrations))
		}
	}

	if err := applyPostgresMigrations(ctx, tx, current, migrations); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit PostgreSQL schema check: %w", err)
	}
	return nil
}

type postgresSchemaState struct {
	missing, empty, hasIdentity, hasHistory bool
}

func inspectPostgresSchema(ctx context.Context, tx *sql.Tx) (postgresSchemaState, error) {
	var schema postgresSchemaState
	// Normal namespace dependencies include relations, routines and types but not default ACLs.
	err := tx.QueryRowContext(ctx, `
		SELECT NOT EXISTS (
			SELECT 1 FROM pg_catalog.pg_depend d WHERE d.refclassid = 'pg_catalog.pg_namespace'::regclass
			AND d.refobjid = n.oid AND d.deptype = 'n'
		), EXISTS (
			SELECT 1 FROM pg_catalog.pg_class c WHERE c.relnamespace = n.oid
			AND c.relname = 'store_identity' AND c.relkind = 'r'
		), EXISTS (
			SELECT 1 FROM pg_catalog.pg_class c WHERE c.relnamespace = n.oid
			AND c.relname = 'schema_migrations' AND c.relkind = 'r'
		)
		FROM pg_catalog.pg_namespace n WHERE n.nspname = 'filecloud'`).Scan(&schema.empty, &schema.hasIdentity, &schema.hasHistory)
	schema.missing = errors.Is(err, sql.ErrNoRows)
	if err != nil && !schema.missing {
		return postgresSchemaState{}, fmt.Errorf("inspect PostgreSQL metadata schema: %w", err)
	}
	return schema, nil
}

func applyPostgresMigrations(ctx context.Context, tx *sql.Tx, current int, migrations []string) error {
	for i := current; i < len(migrations); i++ {
		version := i + 1
		// pgx runs argument-free Exec in simple protocol, including function bodies.
		if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
			return fmt.Errorf("apply PostgreSQL metadata migration %d: %w", version, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO filecloud.schema_migrations(version, applied_at) VALUES ($1, $2)`,
			version, formatTime(time.Now())); err != nil {
			return fmt.Errorf("record PostgreSQL metadata migration %d: %w", version, err)
		}
	}
	return nil
}

func initializePostgresSchema(ctx context.Context, tx *sql.Tx, storeID string, missing bool) error {
	if missing {
		if _, err := tx.ExecContext(ctx, `CREATE SCHEMA filecloud`); err != nil {
			return fmt.Errorf("create PostgreSQL metadata schema: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `
		CREATE TABLE filecloud.store_identity (
			id integer PRIMARY KEY CHECK (id = 1),
			store_id text COLLATE pg_catalog."C" NOT NULL CHECK (store_id <> '')
		);
		CREATE TABLE filecloud.schema_migrations (
			version integer PRIMARY KEY CHECK (version > 0),
			applied_at text COLLATE pg_catalog."C" NOT NULL
		)`); err != nil {
		return fmt.Errorf("create PostgreSQL migration and identity tables: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO filecloud.store_identity(id, store_id) VALUES (1, $1)`, storeID); err != nil {
		return fmt.Errorf("record PostgreSQL store identity: %w", err)
	}
	return nil
}

func readPostgresSchemaVersion(ctx context.Context, tx *sql.Tx, latest int) (int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT version FROM filecloud.schema_migrations ORDER BY version`)
	if err != nil {
		return 0, fmt.Errorf("read PostgreSQL metadata migration history: %w", err)
	}
	defer rows.Close()

	var current int
	for rows.Next() {
		var version int
		if err := rows.Scan(&version); err != nil {
			return 0, fmt.Errorf("scan PostgreSQL metadata migration history: %w", err)
		}
		if version > latest {
			return 0, fmt.Errorf("PostgreSQL metadata schema version %d is newer than supported version %d", version, latest)
		}
		if version != current+1 {
			return 0, fmt.Errorf("PostgreSQL metadata migration history has unexpected version %d (expected %d)", version, current+1)
		}
		current = version
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("iterate PostgreSQL metadata migration history: %w", err)
	}
	if current == 0 {
		return 0, errors.New("PostgreSQL metadata migration history is empty")
	}
	return current, nil
}
