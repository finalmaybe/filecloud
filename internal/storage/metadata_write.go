package storage

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
)

const metadataWriteLockKey int64 = 730214

func isPostgresMetadata(db *sql.DB) bool {
	_, ok := db.Driver().(*stdlib.Driver)
	return ok
}

func beginMetadataWrite(ctx context.Context, db *sql.DB) (*sql.Tx, error) {
	if !isPostgresMetadata(db) {
		return db.BeginTx(ctx, nil)
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	// Acquire the lock in a separate statement so subsequent statements take
	// READ COMMITTED snapshots after the previous writer's transaction ends.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, metadataWriteLockKey); err != nil {
		return nil, errors.Join(err, tx.Rollback())
	}
	return tx, nil
}

func (s *Store) execMetadataWrite(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if !isPostgresMetadata(s.db) {
		return s.db.ExecContext(ctx, query, args...)
	}
	tx, err := beginMetadataWrite(ctx, s.db)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

// PostgreSQL text cannot represent NUL; free-form names and their keys use bytea there.
func (s *Store) metadataName(value string) any {
	if isPostgresMetadata(s.db) {
		return []byte(value)
	}
	return value
}

func metadataFlag(value bool) int {
	if value {
		return 1
	}
	return 0
}

func numberedPlaceholders(start, count int) string {
	var list strings.Builder
	for i := range count {
		if i != 0 {
			list.WriteByte(',')
		}
		list.WriteByte('$')
		list.WriteString(strconv.Itoa(start + i))
	}
	return list.String()
}

// A failed COMMIT may have reached PostgreSQL before the client lost its reply.
// An unsuccessful COMMIT response from the server itself normally confirms rollback.
func postgresCommitOutcomeUnknown(err error) bool {
	if err == nil || errors.Is(err, sql.ErrTxDone) || errors.Is(err, pgx.ErrTxCommitRollback) {
		return false
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		return pgErr.Severity != "ERROR" || pgErr.Code == "40003" ||
			strings.HasPrefix(pgErr.Code, "08") || strings.HasPrefix(pgErr.Code, "57P")
	}
	return true
}
