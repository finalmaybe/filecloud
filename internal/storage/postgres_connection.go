package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	_postgresDSNFile        = "FILECLOUD_POSTGRES_DSN_FILE"
	_postgresConnectTimeout = 5 * time.Second
	_postgresStartupTimeout = 30 * time.Second
	_postgresMaxOpenConns   = 8
	_postgresMaxIdleConns   = 4
	_postgresMaxIdleTime    = 5 * time.Minute
)

func loadPostgresConfig(readOnly bool) (*pgx.ConnConfig, error) {
	path := os.Getenv(_postgresDSNFile)
	if path == "" {
		return nil, errors.New("PostgreSQL metadata requires FILECLOUD_POSTGRES_DSN_FILE")
	}
	// Stat before opening to reject named pipes. The configured path may be a secret mount symlink.
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("FILECLOUD_POSTGRES_DSN_FILE must name a readable regular file")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("FILECLOUD_POSTGRES_DSN_FILE must not grant group or other access")
	}
	// Windows uses the DACL provisioned by the operator rather than POSIX mode bits.
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("read FILECLOUD_POSTGRES_DSN_FILE failed")
	}
	defer file.Close()
	openedInfo, err := file.Stat()
	if err != nil || !os.SameFile(info, openedInfo) || (runtime.GOOS != "windows" && openedInfo.Mode().Perm()&0o077 != 0) {
		return nil, errors.New("FILECLOUD_POSTGRES_DSN_FILE changed while opening")
	}
	const maxDSNSize = 64 << 10
	data, err := io.ReadAll(io.LimitReader(file, maxDSNSize+1))
	if err != nil || len(data) > maxDSNSize {
		return nil, errors.New("read FILECLOUD_POSTGRES_DSN_FILE failed or exceeded its size limit")
	}
	return parsePostgresConfig(strings.TrimSpace(string(data)), readOnly)
}

func parsePostgresConfig(dsn string, readOnly bool) (*pgx.ConnConfig, error) {
	if dsn == "" {
		return nil, errors.New("FILECLOUD_POSTGRES_DSN_FILE is empty")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		// pgx parse errors can include the original DSN, values, or paths from it.
		return nil, errors.New("invalid PostgreSQL connection configuration in FILECLOUD_POSTGRES_DSN_FILE")
	}
	targets := append([]*pgconn.FallbackConfig{{Host: config.Host, Port: config.Port, TLSConfig: config.TLSConfig}}, config.Fallbacks...)
	for _, target := range targets {
		if network, _ := pgconn.NetworkAddress(target.Host, target.Port); network == "unix" {
			continue
		}
		if target.TLSConfig == nil || target.TLSConfig.InsecureSkipVerify || target.TLSConfig.ServerName == "" {
			return nil, errors.New("PostgreSQL TCP connections require sslmode=verify-full and a trusted CA")
		}
	}
	if config.ConnectTimeout <= 0 || config.ConnectTimeout > _postgresConnectTimeout {
		config.ConnectTimeout = _postgresConnectTimeout
	}
	// Do not let arbitrary DSN/PGOPTIONS startup settings change the role, schema, or transaction mode.
	config.RuntimeParams = map[string]string{
		"application_name": "filecloud",
		"client_encoding":  "UTF8",
		"lock_timeout":     "5s",
		// GC and account deletion may unlink files as soon as COMMIT succeeds.
		"synchronous_commit":            "on",
		"search_path":                   "filecloud, pg_temp",
		"default_transaction_isolation": "read committed",
		"default_transaction_read_only": "off",
	}
	if readOnly {
		config.RuntimeParams["default_transaction_read_only"] = "on"
	}
	config.ValidateConnect = func(ctx context.Context, conn *pgconn.PgConn) error {
		if conn.ParameterStatus("server_encoding") != "UTF8" {
			return errPostgresEncoding
		}
		return pgconn.ValidateConnectTargetSessionAttrsPrimary(ctx, conn)
	}
	return config, nil
}

var errPostgresEncoding = errors.New("PostgreSQL metadata requires a UTF-8 database")

func openPostgres(ctx context.Context, config *pgx.ConnConfig, storeID string, initialize, migrate bool) (_ *sql.DB, _ *postgresOwnership, retErr error) {
	ctx, cancel := context.WithTimeout(ctx, _postgresStartupTimeout)
	defer cancel()
	db, ownership, err := connectOwnedPostgres(ctx, config)
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if retErr != nil {
			retErr = errors.Join(retErr, db.Close(), ownership.close())
		}
	}()
	if err := postgresSchema(ctx, db, storeID, initialize, migrate); err != nil {
		return nil, nil, fmt.Errorf("open PostgreSQL metadata schema: %w", err)
	}
	if err := ownership.check(ctx); err != nil {
		return nil, nil, err
	}
	ownership.start()
	return db, ownership, nil
}

// connectOwnedPostgres takes ownership without opening or creating any metadata schema.
func connectOwnedPostgres(ctx context.Context, config *pgx.ConnConfig) (*sql.DB, *postgresOwnership, error) {
	ownership, err := takePostgresOwnership(ctx, config)
	if err != nil {
		return nil, nil, err
	}
	var durable bool
	if err := ownership.conn.QueryRowContext(ctx, `SELECT current_setting('fsync') = 'on'`).Scan(&durable); err != nil || !durable {
		return nil, nil, errors.Join(errors.New("PostgreSQL metadata requires fsync=on"), err, ownership.close())
	}
	workConfig := config.Copy()
	validate := workConfig.ValidateConnect
	workConfig.ValidateConnect = func(ctx context.Context, conn *pgconn.PgConn) error {
		if err := validate(ctx, conn); err != nil {
			return err
		}
		return ownership.validateConnection(ctx, conn)
	}
	db := newPostgresPool(workConfig, ownership)
	db.SetMaxOpenConns(_postgresMaxOpenConns)
	db.SetMaxIdleConns(_postgresMaxIdleConns)
	db.SetConnMaxIdleTime(_postgresMaxIdleTime)
	return db, ownership, nil
}
