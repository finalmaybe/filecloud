package clientapp

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/mingming-cn/filecloud/internal/object"
)

func TestClientCacheSweepRetainsCurrentAndPendingObjects(t *testing.T) {
	pair := newFileReplacementTestPair(t)
	dir, tree := pair.subscriberDir, pair.subscriberTree
	before := readTestBinding(t, dir, tree)
	cached := func(kind, id string) string {
		return filepath.Join(dir, "objects", kind, id[:2], id[2:])
	}
	oldBlock := cached("blocks", object.ID([]byte("incoming original")))
	oldCommit := cached("commits", before.SyncBase)
	currentBlock := cached("blocks", object.ID([]byte("sibling original")))
	marker := filepath.Join(dir, ".last-cache-sweep")
	pair.publishReplacement(t)
	pair.syncSubscriber(t)
	for _, path := range []string{oldBlock, oldCommit, currentBlock} {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	db, err := openClientDB(filepath.Join(dir, _clientDatabaseName), false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Start a sweep, then let another CLI register a checkout before unlink.
	other, err := openClientDB(filepath.Join(dir, _clientDatabaseName), false)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	conn, err := other.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var version int64
	if err := conn.QueryRowContext(t.Context(), "PRAGMA data_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	pending := pendingCheckout{ServerURL: before.ServerURL, LibraryID: before.LibraryID, Worktree: before.Worktree,
		UserID: before.UserID, DeviceID: before.DeviceID, TargetCommit: before.SyncBase, HeadETag: before.HeadETag}
	if err := savePendingCheckout(t.Context(), db, pending); err != nil {
		t.Fatal(err)
	}
	bucket, err := os.Open(filepath.Dir(oldBlock))
	if err != nil {
		t.Fatal(err)
	}
	defer bucket.Close()
	complete, err := sweepCacheBucket(t.Context(), conn, version, bucket, filepath.Base(bucket.Name()), false, nil)
	if err != nil || complete {
		t.Fatal("sweep did not yield to a new checkout", err)
	}
	if err := pruneObjectCache(t.Context(), db, dir, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(oldBlock); err != nil {
		t.Fatal("pending checkout lost its cached block", err)
	}
	if err := clearUnstartedCheckout(t.Context(), db, before.Worktree); err != nil {
		t.Fatal(err)
	}
	pair.syncSubscriber(t)
	for _, path := range []string{oldBlock, oldCommit} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("obsolete object retained: %s: %v", path, err)
		}
	}
	if _, err := os.Stat(currentBlock); err != nil {
		t.Fatal("live block was removed", err)
	}
	assertTestConverged(t, pair.environment, dir, tree)
}
