package clientapp

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/mingming-cn/filecloud/internal/fscompat"
	"github.com/mingming-cn/filecloud/internal/object"
)

// Blocks are shared across bindings and required by checkout recovery. Hold the
// state database's immediate transaction so no new checkout can start using them.
func pruneUnusedBlockCache(ctx context.Context, db *sql.DB, clientDir, worktree string) error {
	blocksPath := filepath.Join(clientDir, "objects", "blocks")
	if worktreeContains(blocksPath, worktree) || worktreeContains(worktree, blocksPath) {
		return errors.New("block cache overlaps the former worktree; retained")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var used bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM bindings) OR EXISTS(SELECT 1 FROM bind_intents) OR EXISTS(SELECT 1 FROM pending_checkouts) OR EXISTS(SELECT 1 FROM pending_publications)`).Scan(&used); err != nil || used {
		return err
	}
	root, err := openVerifiedCacheRoot(clientDir)
	if err != nil {
		return err
	}
	defer root.Close()
	openDir := func(parent *os.File, name string) (*os.File, error) {
		fd, e := openScanChild(int(parent.Fd()), name, true)
		if e != nil {
			return nil, e
		}
		return os.NewFile(uintptr(fd), name), nil
	}
	objects, err := openDir(root, "objects")
	if errors.Is(err, fscompat.ENOENT) {
		return nil
	}
	if err != nil {
		return err
	}
	defer objects.Close()
	blocks, err := openDir(objects, "blocks")
	if errors.Is(err, fscompat.ENOENT) {
		return nil
	}
	if err != nil {
		return err
	}
	defer blocks.Close()
	prefixes, err := readDirectoryNames(blocks, -1)
	if err != nil {
		return err
	}
	for _, prefix := range prefixes {
		if len(prefix) != 2 || strings.Trim(prefix, "0123456789abcdef") != "" {
			continue
		}
		bucket, err := openDir(blocks, prefix)
		if err != nil {
			return err
		}
		err = pruneBlockBucket(ctx, bucket, prefix)
		if err = errors.Join(err, bucket.Close()); err != nil {
			return err
		}
	}
	return nil
}

func pruneBlockBucket(ctx context.Context, bucket *os.File, prefix string) error {
	names, err := readDirectoryNames(bucket, -1)
	if err != nil {
		return err
	}
	for _, name := range names {
		if !object.ValidID(prefix + name) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := fscompat.Unlinkat(int(bucket.Fd()), name, 0); err != nil {
			return err
		}
	}
	return nil
}
