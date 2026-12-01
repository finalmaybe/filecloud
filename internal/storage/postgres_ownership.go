package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	_postgresOwnershipKey      = int64(730213) // separate from the business write transaction key (730214)
	_postgresOwnershipInterval = time.Second
	_postgresOwnershipTimeout  = 2 * time.Second
)

var errPostgresOwnershipLost = errors.New("PostgreSQL metadata ownership lost")

// The bigint form of a PostgreSQL advisory key uses classid for the high 32 bits,
// objid for the low 32 bits, and objsubid=1. Pin all work connections to a server
// where this exact owner session holds the lock, even if the hostname resolves
// differently or pgx falls back to another host.
const postgresOwnershipExists = `EXISTS (
	SELECT 1 FROM pg_catalog.pg_locks AS l
	JOIN pg_catalog.pg_stat_activity AS a ON a.pid = l.pid AND a.datid = l.database
	WHERE l.locktype = 'advisory' AND l.pid = $1::integer AND l.classid = 0 AND l.objid = $2::oid
	  AND l.objsubid = 1 AND l.mode = 'ExclusiveLock' AND l.granted
	  AND a.datname = pg_catalog.current_database() AND a.application_name = $3::text)`

type postgresOwnership struct {
	pool     *sql.DB
	conn     *sql.Conn
	pid      int
	tag      string
	lost     context.Context
	markLost context.CancelFunc
	stop     context.CancelFunc
	stopped  chan struct{}
}

func (o *postgresOwnership) checkAlive() error {
	if o != nil && o.lost.Err() != nil {
		return errPostgresOwnershipLost
	}
	return nil
}

func takePostgresOwnership(ctx context.Context, config *pgx.ConnConfig) (_ *postgresOwnership, retErr error) {
	config = config.Copy()
	tag := "filecloud-ownership-" + newStoreID()
	config.RuntimeParams["application_name"] = tag
	pool := newPostgresPool(config, nil)
	pool.SetMaxOpenConns(1)
	pool.SetMaxIdleConns(0)
	ctx, cancel := context.WithTimeout(ctx, _postgresConnectTimeout)
	defer cancel()
	conn, err := pool.Conn(ctx)
	if err != nil {
		return nil, errors.Join(err, pool.Close())
	}
	defer func() {
		if retErr != nil {
			retErr = errors.Join(retErr, conn.Close(), pool.Close())
		}
	}()
	var acquired bool
	var pid int
	if err := conn.QueryRowContext(ctx,
		`SELECT pg_catalog.pg_try_advisory_lock($1::bigint), pg_catalog.pg_backend_pid()`, _postgresOwnershipKey).Scan(&acquired, &pid); err != nil {
		return nil, fmt.Errorf("take PostgreSQL metadata ownership lock: %w", err)
	}
	if !acquired {
		return nil, errors.New("PostgreSQL metadata database is locked by another process")
	}
	lost, markLost := context.WithCancel(context.Background())
	return &postgresOwnership{pool: pool, conn: conn, pid: pid, tag: tag, lost: lost, markLost: markLost}, nil
}

func (o *postgresOwnership) validateConnection(ctx context.Context, conn *pgconn.PgConn) error {
	if err := o.checkAlive(); err != nil {
		return err
	}
	result := conn.ExecParams(ctx, "SELECT "+postgresOwnershipExists, [][]byte{
		strconv.AppendInt(nil, int64(o.pid), 10),
		strconv.AppendInt(nil, _postgresOwnershipKey, 10),
		[]byte(o.tag),
	}, nil, nil, nil).Read()
	if result.Err != nil {
		return result.Err
	}
	if len(result.Rows) != 1 || len(result.Rows[0]) != 1 || string(result.Rows[0][0]) != "t" {
		return errPostgresOwnershipLost
	}
	return nil
}

func (o *postgresOwnership) check(ctx context.Context) error {
	if err := o.checkAlive(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, _postgresOwnershipTimeout)
	defer cancel()
	var held bool
	// The pinned client connection must still belong to the original backend session.
	if err := o.conn.QueryRowContext(ctx, `SELECT pg_catalog.pg_backend_pid() = $1::integer AND `+postgresOwnershipExists,
		o.pid, _postgresOwnershipKey, o.tag).Scan(&held); err != nil {
		return fmt.Errorf("probe PostgreSQL metadata ownership: %w", err)
	}
	if !held {
		return errPostgresOwnershipLost
	}
	return nil
}

func (o *postgresOwnership) start() {
	ctx, stop := context.WithCancel(context.Background())
	o.stop = stop
	o.stopped = make(chan struct{})
	go func() {
		defer close(o.stopped)
		ticker := time.NewTicker(_postgresOwnershipInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := o.check(ctx); err != nil {
					if ctx.Err() == nil {
						o.markLost()
					}
					return
				}
			}
		}
	}()
}

func (o *postgresOwnership) operationContext(ctx context.Context) (context.Context, func()) {
	if o == nil {
		return ctx, func() {}
	}
	ctx, cancel := context.WithCancelCause(ctx)
	stop := context.AfterFunc(o.lost, func() { cancel(errPostgresOwnershipLost) })
	if o.lost.Err() != nil {
		cancel(errPostgresOwnershipLost)
	}
	return ctx, func() { stop(); cancel(nil) }
}

func (o *postgresOwnership) close() error {
	if o == nil {
		return nil
	}
	if o.stop != nil {
		o.stop()
		<-o.stopped
	}
	ctx, cancel := context.WithTimeout(context.Background(), _postgresOwnershipTimeout)
	defer cancel()
	var released bool
	err := o.conn.QueryRowContext(ctx, `SELECT CASE WHEN pg_catalog.pg_backend_pid() = $1::integer
		THEN pg_catalog.pg_advisory_unlock($2::bigint) ELSE false END`, o.pid, _postgresOwnershipKey).Scan(&released)
	if o.lost.Err() != nil {
		// No confirmed ownership remains; still close the session even if it cannot reply.
		err = nil
	} else if err != nil {
		err = fmt.Errorf("release PostgreSQL metadata ownership: %w", err)
	} else if !released {
		err = errPostgresOwnershipLost
	}
	closeErr := o.conn.Close()
	if errors.Is(closeErr, sql.ErrConnDone) {
		closeErr = nil
	}
	return errors.Join(err, closeErr, o.pool.Close())
}
