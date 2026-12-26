package storage

import (
	"context"
	"database/sql"
	"errors"
	"path"
	"slices"
	"strings"
	"time"
)

// The old album rows lack kinds and sizes, so backfill from the current Heads.
// Keep the generation counter monotonic across the upgrade.
var indexMigration = []string{
	`DROP TABLE photo_items`,
	`DROP TABLE photo_heads`,
	`ALTER TABLE users RENAME COLUMN photo_generation TO index_generation`,
	`CREATE TABLE index_heads (
		owner TEXT NOT NULL, library TEXT NOT NULL, first_gen BIGINT NOT NULL, last_gen BIGINT NOT NULL DEFAULT 0,
		commit_id TEXT NOT NULL, root_id TEXT NOT NULL, PRIMARY KEY(owner,library,first_gen),
		FOREIGN KEY(owner,library) REFERENCES libraries(owner_user_id,id) ON DELETE CASCADE
	)`,
	`CREATE UNIQUE INDEX index_current_head ON index_heads(owner,library) WHERE last_gen=0`,
	`CREATE INDEX index_old_heads ON index_heads(last_gen) WHERE last_gen>0`,
	`CREATE TABLE index_items (
		owner TEXT NOT NULL, library TEXT NOT NULL, path TEXT NOT NULL, first_gen BIGINT NOT NULL, last_gen BIGINT NOT NULL DEFAULT 0,
		modified TEXT NOT NULL, name_key TEXT NOT NULL, kind TEXT NOT NULL, size BIGINT NOT NULL,
		PRIMARY KEY(owner,library,path,first_gen),
		FOREIGN KEY(owner,library) REFERENCES libraries(owner_user_id,id) ON DELETE CASCADE
	)`,
	`CREATE UNIQUE INDEX index_current_item ON index_items(owner,library,path) WHERE last_gen=0`,
	`CREATE INDEX index_old_items ON index_items(last_gen) WHERE last_gen>0`,
	`CREATE INDEX index_modified ON index_items(owner,modified DESC,library DESC,path DESC)`,
	`CREATE INDEX index_library_modified ON index_items(owner,library,modified DESC,path DESC)`,
	`CREATE INDEX index_photo_modified ON index_items(owner,modified DESC,library DESC,path DESC) WHERE kind='photo'`,
	`CREATE INDEX index_library_photo_modified ON index_items(owner,library,modified DESC,path DESC) WHERE kind='photo'`,
	`CREATE INDEX index_size ON index_items(owner,size DESC,library DESC,path DESC) WHERE kind<>'directory'`,
	`CREATE INDEX index_library_size ON index_items(owner,library,size DESC,path DESC) WHERE kind<>'directory'`,
}

// Notifications are hints. The persisted Head comparison also covers a crash
// after publication or multiple publications while a scan is running.
func (s *Store) wakeIndex() {
	select {
	case s.indexWake <- struct{}{}:
	default:
	}
}

func (s *Store) IndexChanges() <-chan struct{} { return s.indexWake }

type IndexJob struct{ Owner, Library, Head, Previous, Root string }

type IndexChange struct {
	Added                   []IndexItem
	Removed, RemovedFolders []string
}

type IndexItem struct {
	Path, ModifiedAt, Kind string
	Size                   int64
}

type IndexEntry struct {
	IndexItem
	LibraryID   string `json:"LibraryId"`
	LibraryName string
	CommitID    string `json:"CommitId"`
}

const pendingIndex = ` FROM libraries l LEFT JOIN index_heads h ON h.owner=l.owner_user_id AND h.library=l.id AND h.last_gen=0
	WHERE l.deleted_until=0 AND l.head_commit_id IS NOT NULL AND (h.commit_id IS NULL OR h.commit_id<>l.head_commit_id)`

func (s *Store) IndexJobs(ctx context.Context) ([]IndexJob, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT l.owner_user_id,l.id,l.head_commit_id,COALESCE(h.commit_id,''),COALESCE(h.root_id,'')`+pendingIndex+`
		ORDER BY l.updated_at,l.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []IndexJob
	for rows.Next() {
		var job IndexJob
		if err := rows.Scan(&job.Owner, &job.Library, &job.Head, &job.Previous, &job.Root); err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

// Read the generation and coverage in one statement so the first page cannot
// silently mix a partial backfill with a later, complete index.
func (s *Store) IndexGeneration(ctx context.Context, owner, library string) (generation int64, ready bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT index_generation, NOT EXISTS(SELECT 1 `+pendingIndex+`
		AND l.owner_user_id=$1 AND ($2='' OR l.id=$2)) FROM users WHERE id=$1`, owner, library).Scan(&generation, &ready)
	if err == nil && !ready {
		// Also retry a failed background pass without walking the tree in a GET.
		s.wakeIndex()
	}
	return
}

func (s *Store) ApplyIndexChanges(ctx context.Context, job IndexJob, root string, changes IndexChange, now time.Time) error {
	tx, err := beginMetadataWrite(ctx, s.db)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Serialize publication of the whole delta, not traversal of the object tree.
	// The monotonic microsecond clock also bounds retention of superseded rows.
	var gen int64
	err = tx.QueryRowContext(ctx, `UPDATE users SET index_generation=CASE WHEN index_generation >= $1 THEN index_generation+1 ELSE $1 END
		WHERE id=$2 AND EXISTS (SELECT 1 FROM libraries WHERE owner_user_id=$2 AND id=$3 AND deleted_until=0 AND head_commit_id=$4)
		AND COALESCE((SELECT commit_id FROM index_heads WHERE owner=$2 AND library=$3 AND last_gen=0),'')=$5
		RETURNING index_generation`, now.UnixMicro(), job.Owner, job.Library, job.Head, job.Previous).Scan(&gen)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrHeadConflict
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE index_heads SET last_gen=$1 WHERE owner=$2 AND library=$3 AND last_gen=0`, gen, job.Owner, job.Library); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO index_heads(owner,library,first_gen,commit_id,root_id) VALUES($1,$2,$3,$4,$5)`, job.Owner, job.Library, gen, job.Head, root); err != nil {
		return err
	}
	const retire = `UPDATE index_items SET last_gen=$1 WHERE owner=$2 AND library=$3 AND last_gen=0`
	for _, folder := range changes.RemovedFolders {
		if folder == "" {
			if _, err := tx.ExecContext(ctx, retire, gen, job.Owner, job.Library); err != nil {
				return err
			}
			break
		}
		// Paths sort bytewise. The byte after '/' is '0'; remove descendants
		// without escaping LIKE. The directory entry itself belongs in Removed.
		if _, err := tx.ExecContext(ctx, retire+` AND path>=$4 AND path<$5`, gen, job.Owner, job.Library, folder+"/", folder+"0"); err != nil {
			return err
		}
	}
	for batch := range slices.Chunk(changes.Removed, 256) {
		args := []any{gen, job.Owner, job.Library}
		for _, p := range batch {
			args = append(args, p)
		}
		if _, err := tx.ExecContext(ctx, retire+` AND path IN (`+numberedPlaceholders(4, len(batch))+`)`, args...); err != nil {
			return err
		}
	}
	for batch := range slices.Chunk(changes.Added, 256) {
		args := []any{job.Owner, job.Library, gen}
		values := make([]string, 0, len(batch))
		for _, item := range batch {
			values = append(values, `($1,$2,$3,`+numberedPlaceholders(len(args)+1, 5)+`)`)
			args = append(args, item.Path, item.ModifiedAt, strings.ToLower(path.Base(item.Path)), item.Kind, item.Size)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO index_items(owner,library,first_gen,path,modified,name_key,kind,size) VALUES `+strings.Join(values, ","), args...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) PruneIndex(ctx context.Context, before time.Time) error {
	for _, table := range []string{"index_items", "index_heads"} {
		if _, err := s.execMetadataWrite(ctx, `DELETE FROM `+table+` WHERE last_gen>0 AND last_gen<$1`, before.UnixMicro()); err != nil {
			return err
		}
	}
	return nil
}

type IndexQuery struct {
	Owner, Library, Mode, Term, Kind, Since string
	Generation                              int64
	After                                   IndexCursor
	Limit                                   int
	Now                                     time.Time
}

type IndexCursor struct {
	Modified, Library, Path string
	Size                    int64
}

// Index rows and Heads are visible in [first_gen, last_gen), with last_gen=0
// denoting an open interval. Deleted libraries and expired snapshots stay
// hidden even when they were visible at the pinned generation.
const visibleIndex = ` FROM index_items i
	JOIN index_heads h ON h.owner=i.owner AND h.library=i.library
	JOIN libraries l ON l.owner_user_id=i.owner AND l.id=i.library
	JOIN published_commits p ON p.owner_user_id=h.owner AND p.library_id=h.library AND p.commit_id=h.commit_id
	CROSS JOIN retention_defaults d
	WHERE i.owner=$2 AND l.deleted_until=0 AND NOT (` + expiredPredicate + `)
	AND i.first_gen<=$3 AND (i.last_gen=0 OR i.last_gen>$3)
	AND h.first_gen<=$3 AND (h.last_gen=0 OR h.last_gen>$3)`

func (s *Store) IndexEntries(ctx context.Context, q IndexQuery) ([]IndexEntry, error) {
	query := `SELECT i.library,l.name,h.commit_id,i.path,i.modified,i.kind,i.size` + visibleIndex
	args := []any{q.Now.Unix(), q.Owner, q.Generation, q.Limit}
	rankColumn, cursorRank := "i.modified", any(q.After.Modified)
	switch q.Mode {
	case "photos":
		query += ` AND i.kind='photo'`
	case "largest":
		query += ` AND i.kind<>'directory'`
		rankColumn, cursorRank = "i.size", q.After.Size
	}
	addFilter := func(predicate string, value any) {
		query += predicate + numberedPlaceholders(len(args)+1, 1)
		args = append(args, value)
	}
	if q.Library != "" {
		addFilter(` AND i.library=`, q.Library)
	}
	switch q.Kind {
	case "", "all":
	case "file":
		if q.Mode != "largest" {
			query += ` AND i.kind<>'directory'`
		}
	case "image":
		query += ` AND i.kind IN ('photo','image')`
	default:
		addFilter(` AND i.kind=`, q.Kind)
	}
	if q.Since != "" {
		addFilter(` AND i.modified>=`, q.Since)
	}
	if q.Term != "" {
		// Literal substring rather than LIKE, including '%' and '_'.
		fn := "instr"
		if isPostgresMetadata(s.db) {
			fn = "strpos"
		}
		query += ` AND ` + fn + `(i.name_key,` + numberedPlaceholders(len(args)+1, 1) + `)>0`
		args = append(args, q.Term)
	}
	if q.After != (IndexCursor{}) {
		query += ` AND (` + rankColumn + `,i.library,i.path)<(` + numberedPlaceholders(len(args)+1, 3) + `)`
		args = append(args, cursorRank, q.After.Library, q.After.Path)
	}
	rows, err := s.db.QueryContext(ctx, query+` ORDER BY `+rankColumn+` DESC,i.library DESC,i.path DESC LIMIT $4`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []IndexEntry{}
	for rows.Next() {
		var item IndexEntry
		if err := rows.Scan(&item.LibraryID, &item.LibraryName, &item.CommitID, &item.Path, &item.ModifiedAt, &item.Kind, &item.Size); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) IndexCategories(ctx context.Context, owner string, generation int64, now time.Time) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT CASE
		WHEN i.kind IN ('video','audio') THEN i.kind
		WHEN i.kind IN ('photo','image') THEN 'image'
		WHEN i.kind IN ('pdf','document','spreadsheet','presentation','text') THEN 'document'
		ELSE 'other' END AS category, SUM(i.size)`+visibleIndex+` AND i.kind<>'directory' GROUP BY category`, now.Unix(), owner, generation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	categories := map[string]int64{"video": 0, "image": 0, "audio": 0, "document": 0, "other": 0}
	for rows.Next() {
		var category string
		var size int64
		if err := rows.Scan(&category, &size); err != nil {
			return nil, err
		}
		categories[category] = size
	}
	return categories, rows.Err()
}
