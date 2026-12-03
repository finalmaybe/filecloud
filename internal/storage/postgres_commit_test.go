package storage

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
)

// Forward the transaction to the real server, losing only its successful commit acknowledgement.
type lostAckConnector struct{ driver.Connector }

func (c lostAckConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return lostAckConn{conn.(*stdlib.Conn)}, nil
}

type lostAckConn struct{ *stdlib.Conn }

func (c lostAckConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := c.Conn.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return lostAckTx{tx}, nil
}

type lostAckTx struct{ driver.Tx }

func (tx lostAckTx) Commit() error {
	if err := tx.Tx.Commit(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

func TestPostgresPublicationWithLostCommitAcknowledgement(t *testing.T) {
	if os.Getenv("FILECLOUD_TEST_POSTGRES_SOCKET") == "" {
		t.Skip("requires PostgreSQL")
	}
	s := openAccountStore(t)
	defer closeAccountStore(t, s)
	ctx, now := t.Context(), time.Now()
	if err := s.CreateUser(ctx, User{ID: "owner", Username: "alice", PasswordHash: "unused"}, now); err != nil {
		t.Fatal(err)
	}
	lib, _, err := s.CreateLibrary(ctx, Library{OwnerUserID: "owner", ID: "library", Name: "library"}, now)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := loadPostgresConfig(false, MetadataOptions{})
	if err != nil {
		t.Fatal(err)
	}
	work := s.db
	s.db = sql.OpenDB(lostAckConnector{stdlib.GetConnector(*cfg)})
	defer func() { s.db.Close(); s.db = work }()
	changed, release := s.headChanges.subscribe(headChangeScope{lib.OwnerUserID, lib.ID})
	defer release()
	_, err = s.UpdateLibraryHead(ctx, lib.OwnerUserID, lib.ID, nil, 0, "candidate", nil, now)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("publication result: %v", err)
	}
	select {
	case <-changed:
	default:
		t.Fatal("waiters were not woken to recheck Head")
	}
	current, err := s.GetLibrary(ctx, lib.OwnerUserID, lib.ID)
	if err != nil || current.HeadCommitID == nil || *current.HeadCommitID != "candidate" || current.HeadVersion != 1 {
		t.Fatalf("publication after lost acknowledgement: %+v, %v", current, err)
	}
}
