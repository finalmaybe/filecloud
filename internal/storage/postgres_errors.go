package storage

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"regexp"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
)

var (
	errPostgresConnect   = errors.New("connect to PostgreSQL metadata database: check connection configuration, authentication, TLS, and primary availability")
	errPostgresOperation = errors.New("PostgreSQL metadata operation failed")
	postgresSQLState     = regexp.MustCompile(`^[0-9A-Z]{5}$`)
)

// Redact at the driver boundary, including lazy pool opens and errors delivered
// by Rows or Commit. Keep SQLSTATE/constraint for the storage error classifiers.
func safePostgresError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, driver.ErrBadConn):
		return driver.ErrBadConn
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	case errors.Is(err, pgx.ErrTxCommitRollback):
		return pgx.ErrTxCommitRollback
	}
	var postgresErr *pgconn.PgError
	if errors.As(err, &postgresErr) && postgresSQLState.MatchString(postgresErr.Code) {
		severity := postgresErr.SeverityUnlocalized
		if severity == "" {
			severity = postgresErr.Severity
		}
		switch severity {
		case "ERROR", "FATAL", "PANIC":
		default:
			severity = "UNKNOWN"
		}
		return &pgconn.PgError{
			Severity: severity, Message: "PostgreSQL metadata operation failed",
			Code: postgresErr.Code, ConstraintName: postgresErr.ConstraintName,
		}
	}
	return errPostgresOperation
}

func newPostgresPool(config *pgx.ConnConfig, ownership *postgresOwnership) *sql.DB {
	return sql.OpenDB(postgresConnector{Connector: stdlib.GetConnector(*config), ownership: ownership})
}

type postgresConnector struct {
	driver.Connector
	ownership *postgresOwnership
}

func (c postgresConnector) Connect(ctx context.Context) (driver.Conn, error) {
	if err := c.ownership.checkAlive(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, _postgresConnectTimeout)
	defer cancel()
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case errors.Is(err, errPostgresEncoding):
			return nil, errPostgresEncoding
		case errors.Is(err, errPostgresOwnershipLost):
			return nil, errPostgresOwnershipLost
		default:
			return nil, errPostgresConnect
		}
	}
	return postgresDriverConn{Conn: conn.(*stdlib.Conn), ownership: c.ownership}, nil
}

type postgresDriverConn struct {
	*stdlib.Conn
	ownership *postgresOwnership
}

func (c postgresDriverConn) ResetSession(ctx context.Context) error {
	if c.ownership.checkAlive() != nil {
		return driver.ErrBadConn
	}
	return safePostgresError(c.Conn.ResetSession(ctx))
}

func (c postgresDriverConn) Ping(ctx context.Context) error {
	if err := c.ownership.checkAlive(); err != nil {
		return err
	}
	return safePostgresError(c.Conn.Ping(ctx))
}

func (c postgresDriverConn) Close() error { return safePostgresError(c.Conn.Close()) }

func (c postgresDriverConn) Prepare(query string) (driver.Stmt, error) {
	return c.PrepareContext(context.Background(), query)
}

func (c postgresDriverConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if err := c.ownership.checkAlive(); err != nil {
		return nil, err
	}
	stmt, err := c.Conn.PrepareContext(ctx, query)
	if err != nil {
		return nil, safePostgresError(err)
	}
	return postgresDriverStmt{stmt.(*stdlib.Stmt), c.ownership}, nil
}

func (c postgresDriverConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c postgresDriverConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if err := c.ownership.checkAlive(); err != nil {
		return nil, err
	}
	tx, err := c.Conn.BeginTx(ctx, opts)
	if err != nil {
		return nil, safePostgresError(err)
	}
	return postgresDriverTx{tx, c.ownership}, nil
}

func (c postgresDriverConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if err := c.ownership.checkAlive(); err != nil {
		return nil, err
	}
	res, err := c.Conn.ExecContext(ctx, query, args)
	return res, safePostgresError(err)
}

func (c postgresDriverConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if err := c.ownership.checkAlive(); err != nil {
		return nil, err
	}
	return wrapPostgresRows(c.Conn.QueryContext(ctx, query, args))
}

type postgresDriverTx struct {
	driver.Tx
	ownership *postgresOwnership
}

func (t postgresDriverTx) Commit() error {
	if err := t.ownership.checkAlive(); err != nil {
		return errors.Join(err, t.Rollback())
	}
	return safePostgresError(t.Tx.Commit())
}

func (t postgresDriverTx) Rollback() error { return safePostgresError(t.Tx.Rollback()) }

type postgresDriverStmt struct {
	*stdlib.Stmt
	ownership *postgresOwnership
}

func (s postgresDriverStmt) Close() error { return safePostgresError(s.Stmt.Close()) }

func (s postgresDriverStmt) Exec(args []driver.Value) (driver.Result, error) {
	if err := s.ownership.checkAlive(); err != nil {
		return nil, err
	}
	res, err := s.Stmt.Exec(args)
	return res, safePostgresError(err)
}

func (s postgresDriverStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	if err := s.ownership.checkAlive(); err != nil {
		return nil, err
	}
	res, err := s.Stmt.ExecContext(ctx, args)
	return res, safePostgresError(err)
}

func (s postgresDriverStmt) Query(args []driver.Value) (driver.Rows, error) {
	if err := s.ownership.checkAlive(); err != nil {
		return nil, err
	}
	return wrapPostgresRows(s.Stmt.Query(args))
}

func (s postgresDriverStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	if err := s.ownership.checkAlive(); err != nil {
		return nil, err
	}
	return wrapPostgresRows(s.Stmt.QueryContext(ctx, args))
}

type postgresDriverRows struct{ *stdlib.Rows }

func (r postgresDriverRows) Close() error { return safePostgresError(r.Rows.Close()) }

func (r postgresDriverRows) Next(dest []driver.Value) error {
	err := r.Rows.Next(dest)
	if err == io.EOF {
		// stdlib also surfaces a transport EOF through Next. Close checks the
		// underlying Rows error so a truncated result cannot appear complete.
		if err = r.Rows.Close(); err == nil {
			return io.EOF
		}
	}
	return safePostgresError(err)
}

func wrapPostgresRows(rows driver.Rows, err error) (driver.Rows, error) {
	if err != nil {
		return nil, safePostgresError(err)
	}
	return postgresDriverRows{rows.(*stdlib.Rows)}, nil
}
