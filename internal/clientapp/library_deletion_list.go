package clientapp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

const deletionPageSize = 50
const deletionPageSchema = `CREATE TABLE sync_deletion_pages (
 worktree TEXT NOT NULL REFERENCES pending_publications(worktree) ON DELETE CASCADE,
 page_offset INTEGER NOT NULL, paths TEXT NOT NULL, PRIMARY KEY(worktree, page_offset)) WITHOUT ROWID`

type deletionImpact struct {
	tracked int64
	paths   []string
}

func compareDeletionPaths(tracked map[string]bool, paths []checkoutPath) deletionImpact {
	present := make(map[string]bool, len(paths))
	for _, p := range paths {
		present[p.path] = true
	}
	impact := deletionImpact{tracked: int64(len(tracked))}
	for path := range tracked {
		if !present[path] {
			impact.paths = append(impact.paths, path)
		}
	}
	return impact
}

func (d deletionImpact) fields() _syncPublicationFields {
	deleted := int64(len(d.paths))
	return _syncPublicationFields{DeletionCount: deleted, TrackedCount: d.tracked, RequiresDeleteConfirmation: protectedDeletion(deleted, d.tracked)}
}

func validateDeletionPageSchema(ctx context.Context, db clientSchemaQuerier) error {
	var schema string
	if err := db.QueryRowContext(ctx, `SELECT sql FROM sqlite_schema WHERE type='table' AND name='sync_deletion_pages'`).Scan(&schema); err != nil || canonicalSQLiteSQL(schema) != canonicalSQLiteSQL(deletionPageSchema) {
		return errors.Join(errors.New("invalid sync deletion list schema"), err)
	}
	return nil
}

func writeDeletionPages(ctx context.Context, tx *sql.Tx, worktree string, pending _syncPublicationState, paths []string) error {
	if int64(len(paths)) != pending.DeletionCount {
		return errors.New("deletion paths do not match the protected candidate")
	}
	slices.Sort(paths)
	for offset := 0; offset < len(paths); offset += deletionPageSize {
		page, err := json.Marshal(paths[offset:min(offset+deletionPageSize, len(paths))])
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO sync_deletion_pages(worktree,page_offset,paths) VALUES (?,?,?)`, worktree, offset, string(page)); err != nil {
			return err
		}
	}
	return nil
}

// A candidate saved before v27 has counts but no pages. Only backfill after sync has
// verified its captured root (and reconstructed the exact candidate in a merge).
func (r _syncPublicationRound) completeDeletionList(ctx context.Context, pending _syncPublicationState, snapshot worktreeSnapshot, impact *deletionImpact) error {
	worktree := r.binding.Worktree
	var exists bool
	if err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sync_deletion_pages WHERE worktree=? AND page_offset=0)`, worktree).Scan(&exists); err != nil || exists {
		return err
	}
	if impact == nil {
		direct := compareDeletionPaths(participatingTrackedPaths(r.options.scanConfig), snapshot.paths)
		impact = &direct
	}
	if impact.tracked != pending.TrackedCount {
		return errors.New("tracked paths no longer match the protected candidate")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := writeDeletionPages(ctx, tx, worktree, pending, impact.paths); err != nil {
		return err
	}
	return tx.Commit()
}

type deletionPage struct {
	Paths      []string
	NextOffset int64
}

func readDeletionPage(ctx context.Context, tx clientSchemaQuerier, worktree string, offset, total int64) (*deletionPage, error) {
	if offset >= total {
		return nil, errors.New("deletion list offset is outside the candidate")
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='sync_deletion_pages')`).Scan(&exists); err != nil {
		return nil, err
	}
	page := &deletionPage{}
	if !exists {
		return page, nil // Read-only status must not migrate an older database.
	}
	var data string
	err := tx.QueryRowContext(ctx, `SELECT paths FROM sync_deletion_pages WHERE worktree=? AND page_offset=?`, worktree, offset).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) && offset == 0 {
		return page, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(data), &page.Paths); err != nil || int64(len(page.Paths)) != min(deletionPageSize, total-offset) {
		return nil, errors.New("incomplete sync deletion list page")
	}
	if end := offset + int64(len(page.Paths)); end < total {
		page.NextOffset = end
	}
	return page, nil
}
