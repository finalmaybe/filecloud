package clientapp

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mingming-cn/filecloud/internal/fscompat"
	"github.com/mingming-cn/filecloud/internal/object"
)

// Cache a block ID for single-block files, canonical File bytes otherwise.
// Directory membership, filtering and final identity checks are always recomputed.
const scanCacheSchema = `CREATE TABLE scan_file_cache (
	worktree TEXT NOT NULL REFERENCES bindings(worktree) ON DELETE CASCADE,
	path TEXT NOT NULL, stamp TEXT NOT NULL, verified_at INTEGER NOT NULL,
	file_data BLOB NOT NULL, PRIMARY KEY(worktree, path))`

const scanCacheLifetime = 10 * time.Minute

type verifiedScanFile struct {
	stamp, id string
	data      []byte
	blocks    []string
	dirty     bool
}

type scanFileCache map[string]verifiedScanFile

func scanStamp(s fileState) string {
	if s.size == 0 || s.inode == 0 || s.ctime == (fscompat.Timespec{}) {
		return ""
	}
	// Never reuse a stamp created before mmap writeback was accounted for.
	return fmt.Sprintf("v2:%d:%d:%d:%d:%d:%d:%d:%d:%d", s.device, s.inode, s.mode, s.nlink, s.size,
		s.mtime.Sec, s.mtime.Nsec, s.ctime.Sec, s.ctime.Nsec)
}

func (files scanFileCache) lookup(path, stamp string, size int64) (verifiedScanFile, bool) {
	entry, ok := files[path]
	if !ok || stamp == "" || entry.stamp != stamp {
		return verifiedScanFile{}, false
	}
	if entry.blocks != nil {
		return entry, true
	}
	if len(entry.data) == 64 {
		// A raw block ID is not trusted: reconstruct the File and compare its
		// canonical digest with the independently indexed FileId.
		file := object.File{Blocks: []string{string(entry.data)}, Size: size}
		data, err := file.CanonicalBytes()
		if err != nil || object.ID(data) != entry.id {
			return verifiedScanFile{}, false
		}
		entry.data, entry.blocks = data, file.Blocks
	} else {
		file, err := object.VerifyFile(entry.data, entry.id)
		if err != nil || file.Size != size {
			return verifiedScanFile{}, false
		}
		entry.blocks = file.Blocks
	}
	files[path] = entry
	return entry, true
}

// Hints only discard prior evidence. The scanner still verifies the full tree.
func (files scanFileCache) invalidate(paths []string) {
	if len(paths) == 0 {
		return
	}
	changed := make(map[string]bool, len(paths))
	for _, path := range paths {
		if path == "." {
			clear(files)
			return
		}
		changed[path] = true
	}
	for path := range files {
		for name := path; name != ""; {
			if changed[name] {
				delete(files, path)
				break
			}
			i := strings.LastIndexByte(name, '/')
			if i < 0 {
				break
			}
			name = name[:i]
		}
	}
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
	var dirty []string
	for path, entry := range files {
		if entry.dirty {
			dirty = append(dirty, path)
		}
	}
	if len(dirty) == 0 {
		return nil
	}
	// Match path_index traversal order to avoid random page reads on the next scan.
	slices.Sort(dirty)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `INSERT OR REPLACE INTO scan_file_cache(worktree,path,stamp,verified_at,file_data)
		SELECT worktree,path,?,?,? FROM path_index WHERE worktree=? AND path=? AND object_id=? AND actual_mtime<>''`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	now := time.Now().Unix()
	for _, path := range dirty {
		entry := files[path]
		data := entry.data
		if len(entry.blocks) == 1 {
			data = []byte(entry.blocks[0])
		}
		if _, err := stmt.ExecContext(ctx, entry.stamp, now, data, worktree, path, entry.id); err != nil {
			return err
		}
	}
	return tx.Commit()
}
