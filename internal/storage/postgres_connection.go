package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// PostgresDSNFileEnv names the existing environment fallback for the DSN file path.
const PostgresDSNFileEnv = "FILECLOUD_POSTGRES_DSN_FILE"

const (
	_postgresConnectTimeout = 5 * time.Second
	_postgresStartupTimeout = 30 * time.Second
	_postgresMaxOpenConns   = 8
	_postgresMaxIdleConns   = 4
	_postgresMaxIdleTime    = 5 * time.Minute
)

func loadPostgresConfig(readOnly bool, options MetadataOptions) (*pgx.ConnConfig, error) {
	var path string
	if options.PostgresDSNFile == nil {
		path = os.Getenv(PostgresDSNFileEnv)
	} else {
		path = *options.PostgresDSNFile
	}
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
	return parsePostgresConfig(strings.TrimSpace(string(data)), readOnly, options)
}

// Parser errors can contain the DSN, credential values, or paths from it.
var errPostgresConfig = errors.New("invalid PostgreSQL connection configuration in FILECLOUD_POSTGRES_DSN_FILE")

func parsePostgresConfig(dsn string, readOnly bool, options MetadataOptions) (*pgx.ConnConfig, error) {
	if dsn == "" {
		return nil, errors.New("FILECLOUD_POSTGRES_DSN_FILE is empty")
	}
	if options.PostgresNoTLS {
		var ok bool
		dsn, ok = postgresDSNWithoutTLS(dsn)
		if !ok {
			return nil, errPostgresConfig
		}
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, errPostgresConfig
	}
	targets := append([]*pgconn.FallbackConfig{{Host: config.Host, Port: config.Port, TLSConfig: config.TLSConfig}}, config.Fallbacks...)
	for _, target := range targets {
		if options.PostgresNoTLS {
			if target.TLSConfig != nil {
				return nil, errors.New("could not disable TLS for PostgreSQL connections")
			}
			continue
		}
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

// Override TLS before pgx parses the config: sslrootcert is processed before
// sslmode=disable, and sslrootcert=system would reinstate verify-full. DSN
// settings override values inherited from the environment or a pgx service.
func postgresDSNWithoutTLS(dsn string) (string, bool) {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			return "", false
		}
		query, err := url.ParseQuery(u.RawQuery)
		if err != nil {
			return "", false
		}
		query.Set("sslmode", "disable")
		query.Set("sslrootcert", "")
		query.Set("sslnegotiation", "")
		u.RawQuery = query.Encode()
		return u.String(), true
	}

	const space = " \t\n\r\v\f"
	var result strings.Builder
	result.WriteString("sslmode=disable sslrootcert='' sslnegotiation=''")
	for rest := strings.TrimLeft(dsn, space); rest != ""; rest = strings.TrimLeft(rest, space) {
		eq := strings.IndexByte(rest, '=')
		if eq < 0 {
			return "", false
		}
		key := strings.Trim(rest[:eq], space)
		if key == "" {
			return "", false
		}
		value := strings.TrimLeft(rest[eq+1:], space)
		end, ok := postgresKeywordValueEnd(value, space)
		if !ok {
			return "", false
		}
		// Keep all other settings verbatim, including escapes and values that
		// themselves contain text that looks like a TLS setting.
		n := len(rest) - len(value) + end
		switch key {
		case "sslmode", "sslrootcert", "sslnegotiation":
		default:
			result.WriteByte(' ')
			result.WriteString(rest[:n])
		}
		rest = rest[n:]
	}
	return result.String(), true
}

// postgresKeywordValueEnd scans one pgx keyword/value token, stopping before
// any separating whitespace.
func postgresKeywordValueEnd(value, space string) (int, bool) {
	quoted := strings.HasPrefix(value, "'")
	start := 0
	if quoted {
		start = 1
	}
	for i := start; i < len(value); i++ {
		c := value[i]
		if quoted && c == '\'' {
			return i + 1, true
		}
		if !quoted && strings.IndexByte(space, c) >= 0 {
			return i, true
		}
		if c == '\\' {
			i++
			if i == len(value) {
				return 0, false
			}
		}
	}
	return len(value), !quoted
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
