package clientapp

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/mingming-cn/filecloud/internal/fscompat"
	"github.com/mingming-cn/filecloud/internal/object"
)

// Only cache canonical File objects. Directory membership, path filtering and the
// final identity checks are recomputed on every scan.
const scanCacheSchema = `CREATE TABLE scan_file_cache (
	worktree TEXT NOT NULL REFERENCES bindings(worktree) ON DELETE CASCADE,
	path TEXT NOT NULL, stamp TEXT NOT NULL, verified_at INTEGER NOT NULL,
	file_data BLOB NOT NULL, PRIMARY KEY(worktree, path))`

const (
	scanCacheLifetime = 10 * time.Minute
	minCachedFileSize = 64 << 10
)

type verifiedScanFile struct {
	stamp, id string
	data      []byte
	dirty     bool
}

type scanFileCache map[string]verifiedScanFile

func scanStamp(s fileState) string {
	// Limit the persistent index to larger files. Never rely on size and mtime alone.
	if s.size < minCachedFileSize || s.inode == 0 || s.ctime == (fscompat.Timespec{}) {
		return ""
	}
	return fmt.Sprintf("%d:%d:%d:%d:%d:%d:%d:%d:%d", s.device, s.inode, s.mode, s.nlink, s.size,
		s.mtime.Sec, s.mtime.Nsec, s.ctime.Sec, s.ctime.Nsec)
}

func (files scanFileCache) lookup(path, stamp string, size int64) (verifiedScanFile, []string, bool) {
	entry, ok := files[path]
	if !ok || stamp == "" || entry.stamp != stamp {
		return verifiedScanFile{}, nil, false
	}
	file, err := object.VerifyFile(entry.data, entry.id)
	return entry, file.Blocks, err == nil && file.Size == size
}

func loadScanFileCache(ctx context.Context, db *sql.DB, worktree string) (scanFileCache, error) {
	// Derive the expected object ID from the materialized baseline, not the
	// cache. Hits do not extend the time until the next full read.
	now := time.Now()
	rows, err := db.QueryContext(ctx, `SELECT c.path, c.stamp, i.object_id, c.file_data
		FROM scan_file_cache c JOIN path_index i USING(worktree, path)
		WHERE c.worktree=? AND i.type='File' AND i.actual_mtime<>''
		AND c.verified_at>? AND c.verified_at<=? AND length(c.file_data)<=?`,
		worktree, now.Add(-scanCacheLifetime).Unix(), now.Unix(), object.MaxFileObjectSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	files := make(scanFileCache)
	for rows.Next() {
		var path string
		var entry verifiedScanFile
		if err := rows.Scan(&path, &entry.stamp, &entry.id, &entry.data); err != nil {
			return nil, err
		}
		files[path] = entry
	}
	return files, rows.Err()
}

func (files scanFileCache) save(ctx context.Context, db *sql.DB, worktree string) error {
	var tx *sql.Tx
	now := time.Now().Unix()
	for path, entry := range files {
		if !entry.dirty {
			continue
		}
		if tx == nil {
			var err error
			tx, err = db.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			defer tx.Rollback()
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO scan_file_cache(worktree,path,stamp,verified_at,file_data)
			SELECT worktree,path,?,?,? FROM path_index WHERE worktree=? AND path=? AND object_id=? AND actual_mtime<>''`,
			entry.stamp, now, entry.data, worktree, path, entry.id); err != nil {
			return err
		}
	}
	if tx == nil {
		return nil
	}
	return tx.Commit()
}
