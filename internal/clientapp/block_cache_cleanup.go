package clientapp

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mingming-cn/filecloud/internal/fscompat"
	"github.com/mingming-cn/filecloud/internal/object"
)

const cacheSweepInterval = time.Hour

// The cache is shared by every binding in one client.db. A pending checkout
// may need its old objects even when offline, so defer the entire sweep.
func pruneObjectCache(ctx context.Context, db *sql.DB, clientDir, formerTree string) error {
	objectsPath := filepath.Join(clientDir, "objects")
	if _, err := os.Lstat(objectsPath); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	marker := filepath.Join(clientDir, ".last-cache-sweep")
	if formerTree == "" {
		if info, err := os.Lstat(marker); err == nil && time.Since(info.ModTime()) < cacheSweepInterval {
			return nil
		}
	} else if worktreeContains(objectsPath, formerTree) || worktreeContains(formerTree, objectsPath) {
		return errors.New("object cache overlaps the former worktree; retained")
	}
	root, err := openVerifiedCacheRoot(clientDir)
	if err != nil {
		return err
	}
	defer root.Close()
	objects, err := openCacheFolder(root, "objects")
	if err != nil {
		return err
	}
	defer objects.Close()

	// Plan without holding the SQLite writer lock during filesystem reads.
	// data_version is comparable only on the very same connection.
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var version int64
	if err := conn.QueryRowContext(ctx, "PRAGMA data_version").Scan(&version); err != nil {
		return err
	}
	var busy bool
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM bind_intents) OR EXISTS(SELECT 1 FROM pending_checkouts)
		OR EXISTS(SELECT 1 FROM pending_publications) OR EXISTS(SELECT 1 FROM fs_actions)`).Scan(&busy); err != nil || busy {
		return err
	}
	live, err := indexedCacheObjects(ctx, conn, objectsPath)
	if err != nil {
		return err
	}
	// Visit file descriptors before blocks so shared block references are known.
	for _, kind := range []string{"files", "blocks", "directories", "commits"} {
		dir, err := openCacheFolder(objects, kind)
		if errors.Is(err, fscompat.ENOENT) {
			continue
		}
		if err != nil {
			return err
		}
		complete, err := sweepCacheKind(ctx, conn, version, dir, live)
		if err = errors.Join(err, dir.Close()); err != nil || !complete {
			return err
		}
	}
	f, err := os.CreateTemp(clientDir, ".cache-sweep-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), marker)
}

func openCacheFolder(parent *os.File, name string) (*os.File, error) {
	fd, err := openScanChild(int(parent.Fd()), name, true)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func indexedCacheObjects(ctx context.Context, conn *sql.Conn, objectsPath string) (map[string]bool, error) {
	rows, err := conn.QueryContext(ctx, `SELECT worktree,sync_base_commit,sync_base_root FROM bindings
		UNION ALL SELECT '',object_id,'' FROM path_index`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	live := make(map[string]bool)
	for rows.Next() {
		var tree, id, root string
		if err := rows.Scan(&tree, &id, &root); err != nil {
			return nil, err
		}
		if tree != "" {
			if worktreeContains(objectsPath, tree) || worktreeContains(tree, objectsPath) {
				return nil, errors.New("object cache overlaps a worktree; retained")
			}
			live[root] = true
		}
		live[id] = true
	}
	return live, rows.Err()
}

func sweepCacheKind(ctx context.Context, conn *sql.Conn, version int64, dir *os.File, live map[string]bool) (bool, error) {
	prefixes, err := readDirectoryNames(dir, -1)
	if err != nil {
		return false, err
	}
	for _, prefix := range prefixes {
		if len(prefix) != 2 || strings.Trim(prefix, "0123456789abcdef") != "" {
			continue
		}
		bucket, err := openCacheFolder(dir, prefix)
		if err != nil {
			return false, err
		}
		complete, err := sweepCacheBucket(ctx, conn, version, bucket, prefix, dir.Name() == "files", live)
		if err = errors.Join(err, bucket.Close()); err != nil || !complete {
			return false, err
		}
	}
	return true, nil
}

func sweepCacheBucket(ctx context.Context, conn *sql.Conn, version int64, bucket *os.File, prefix string, files bool, live map[string]bool) (bool, error) {
	names, err := readDirectoryNames(bucket, -1)
	if err != nil {
		return false, err
	}
	var stale []string
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		id := prefix + name
		if !object.ValidID(id) {
			continue
		}
		if !live[id] {
			stale = append(stale, name)
		} else if files {
			data, found, err := readCacheFile(bucket, name)
			if err != nil || !found {
				return false, err
			}
			file, err := object.VerifyFile(data, id)
			if err != nil {
				return false, err
			}
			for _, block := range file.Blocks {
				live[block] = true
			}
		}
	}
	if len(stale) == 0 {
		return true, nil
	}
	// An immediate transaction prevents a new checkout from claiming a block
	// between this check and unlink. Yield to concurrent syncs between buckets.
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var current int64
	if err := tx.QueryRowContext(ctx, "PRAGMA data_version").Scan(&current); err != nil || current != version {
		return false, err
	}
	for _, name := range stale {
		if err := fscompat.Unlinkat(int(bucket.Fd()), name, 0); err != nil && !errors.Is(err, fscompat.ENOENT) {
			return false, err
		}
	}
	return true, tx.Commit()
}
