package storage

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestPostgresCommitOutcomeUnknown(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"success", nil, false},
		{"already rolled back by database/sql", sql.ErrTxDone, false},
		{"server returned ROLLBACK", pgx.ErrTxCommitRollback, false},
		{"deferred foreign key violation", &pgconn.PgError{Severity: "ERROR", Code: "23503"}, false},
		{"lost commit response", io.ErrUnexpectedEOF, true},
		{"server reported completion unknown", &pgconn.PgError{Severity: "ERROR", Code: "40003"}, true},
		{"connection failure", &pgconn.PgError{Severity: "ERROR", Code: "08006"}, true},
		{"server shutdown", &pgconn.PgError{Severity: "ERROR", Code: "57P01"}, true},
		{"fatal server error", &pgconn.PgError{Severity: "FATAL", Code: "XX000"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.err
			if _, ok := err.(*pgconn.PgError); ok {
				err = safePostgresError(err)
			}
			if err != nil {
				err = fmt.Errorf("commit failed: %w", err)
			}
			if got := postgresCommitOutcomeUnknown(err); got != tc.want {
				t.Errorf("postgresCommitOutcomeUnknown(%v) = %v, want %v", err, got, tc.want)
			}
		})
	}
}

func TestIsUsernameConflictMatchesPostgresConstraint(t *testing.T) {
	for _, tc := range []struct {
		name, code, constraint string
		want                   bool
	}{
		{"canonical username", "23505", "users_username_key_key", true},
		{"account id", "23505", "users_pkey", false},
		{"unexpected SQLSTATE", "23503", "users_username_key_key", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := errors.Join(&pgconn.PgError{Code: tc.code, ConstraintName: tc.constraint}, sql.ErrTxDone)
			if got := isUsernameConflict(err); got != tc.want {
				t.Errorf("isUsernameConflict(%v) = %v, want %v", err, got, tc.want)
			}
		})
	}
}
