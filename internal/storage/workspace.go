package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"path"
	"time"
)

var workspaceMigration = []string{
	`ALTER TABLE access_tokens ADD COLUMN last_seen TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE access_tokens ADD COLUMN client_type TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE libraries ADD COLUMN deleted_until BIGINT NOT NULL DEFAULT 0`,
	`CREATE TABLE public_links (
		id TEXT PRIMARY KEY NOT NULL, owner TEXT NOT NULL, library TEXT NOT NULL,
		path TEXT NOT NULL, snapshot TEXT NOT NULL, kind TEXT NOT NULL CHECK(kind IN ('File','Directory','Collect')),
		password_hash TEXT NOT NULL, expires BIGINT NOT NULL, remaining INTEGER NOT NULL,
		FOREIGN KEY(owner,library) REFERENCES libraries(owner_user_id,id) ON DELETE CASCADE
	)`,
	`CREATE INDEX public_links_owner ON public_links(owner,library,expires)`,
	`CREATE TABLE file_marks (
		owner TEXT NOT NULL, library TEXT NOT NULL, path TEXT NOT NULL, favorite INTEGER NOT NULL DEFAULT 0,
		visited BIGINT NOT NULL DEFAULT 0, PRIMARY KEY(owner,library,path),
		FOREIGN KEY(owner,library) REFERENCES libraries(owner_user_id,id) ON DELETE CASCADE
	)`,
}

var appearanceMigration = []string{
	`ALTER TABLE public_links ADD COLUMN views BIGINT NOT NULL DEFAULT 0`,
	`ALTER TABLE public_links ADD COLUMN downloads BIGINT NOT NULL DEFAULT 0`,
	`ALTER TABLE public_links ADD COLUMN last_viewed BIGINT NOT NULL DEFAULT 0`,
	`ALTER TABLE file_marks ADD COLUMN appearance TEXT NOT NULL DEFAULT ''`,
}

type DeviceSession struct {
	ID                                     int64
	Device, Client, Created, Seen, Expires string
	Current                                bool
}

func (s *Store) DeviceSessions(ctx context.Context, user string, current [sha256.Size]byte, now time.Time) ([]DeviceSession, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,device_name,client_type,created_at,COALESCE(NULLIF(last_seen,''),created_at),expires_at,token_hash=$1
		FROM access_tokens WHERE user_id=$2 AND revoked_at IS NULL AND expires_at>$3 ORDER BY 7 DESC,5 DESC,id DESC`, current[:], user, formatTime(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []DeviceSession
	for rows.Next() {
		var d DeviceSession
		if err := rows.Scan(&d.ID, &d.Device, &d.Client, &d.Created, &d.Seen, &d.Expires, &d.Current); err != nil {
			return nil, err
		}
		result = append(result, d)
	}
	return result, rows.Err()
}

func (s *Store) RevokeOtherSessions(ctx context.Context, user string, current [sha256.Size]byte, id int64, now time.Time) error {
	_, err := s.execMetadataWrite(ctx, `UPDATE access_tokens SET revoked_at=$1 WHERE user_id=$2 AND token_hash<>$3 AND (id=$4 OR $4=0) AND revoked_at IS NULL AND expires_at>$1`, formatTime(now), user, current[:], id)
	return err
}

type DeletedLibrary struct {
	ID, Name string
	Until    time.Time
}

func (s *Store) DeletedLibraries(ctx context.Context, owner string, now time.Time) ([]DeletedLibrary, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,deleted_until FROM libraries WHERE owner_user_id=$1 AND deleted_until>$2 ORDER BY deleted_until DESC,id`, owner, now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []DeletedLibrary
	for rows.Next() {
		var d DeletedLibrary
		var until int64
		if err := rows.Scan(&d.ID, &d.Name, &until); err != nil {
			return nil, err
		}
		d.Until = time.Unix(until, 0).UTC()
		result = append(result, d)
	}
	return result, rows.Err()
}

func (s *Store) RenameLibrary(ctx context.Context, owner, id, old, name string, now time.Time) error {
	display, key := CanonicalLibraryName(name)
	res, err := s.execMetadataWrite(ctx, `UPDATE libraries SET name=$1,name_key=$2,updated_at=$3 WHERE owner_user_id=$4 AND id=$5 AND name=$6 AND deleted_until=0 AND NOT EXISTS (SELECT 1 FROM libraries WHERE owner_user_id=$4 AND id<>$5 AND name_key=$2)`, s.metadataName(display), s.metadataName(key), formatTime(now), owner, id, s.metadataName(old))
	return requireAffectedRow(res, err, ErrLibraryExists)
}

// The library stays a GC root during the recovery window. No empty Head is
// ever published to devices, and restoring does not resurrect access grants.
func (s *Store) TrashLibrary(ctx context.Context, owner, id, name string, version int64, now time.Time) error {
	tx, err := beginMetadataWrite(ctx, s.db)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE libraries SET deleted_until=$1, updated_at=$2 WHERE owner_user_id=$3 AND id=$4 AND name=$5 AND head_version=$6 AND deleted_until=0`, now.Add(30*24*time.Hour).Unix(), formatTime(now), owner, id, s.metadataName(name), version)
	if err := requireAffectedRow(res, err, ErrHeadConflict); err != nil {
		return err
	}
	for _, query := range []string{`DELETE FROM public_links WHERE owner=$1 AND library=$2`, `DELETE FROM dav_credentials WHERE owner=$1 AND library=$2`} {
		if _, err := tx.ExecContext(ctx, query, owner, id); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.headChanges.notify(headChangeScope{owner, id})
	return nil
}
func (s *Store) RestoreLibrary(ctx context.Context, owner, id string, now time.Time) error {
	res, err := s.execMetadataWrite(ctx, `UPDATE libraries SET deleted_until=0,updated_at=$1 WHERE owner_user_id=$2 AND id=$3 AND deleted_until>$4`, formatTime(now), owner, id, now.Unix())
	if err := requireAffectedRow(res, err, ErrLibraryNotFound); err != nil {
		return err
	}
	s.wakeIndex()
	return nil
}

type PublicLink struct {
	ID, Owner, Library, LibraryName, Path, Snapshot, Kind, PasswordHash string
	Expired                                                             bool
	Expires, Views, Downloads, LastViewed                               int64
	Remaining                                                           int
}

func (s *Store) CreateLink(ctx context.Context, l PublicLink, headVersion int64) error {
	res, err := s.execMetadataWrite(ctx, `INSERT INTO public_links(id,owner,library,path,snapshot,kind,password_hash,expires,remaining)
		SELECT $1,owner_user_id,id,$2,$3,$4,$5,$6,$7 FROM libraries
		WHERE owner_user_id=$8 AND id=$9 AND deleted_until=0 AND head_version=$10`,
		l.ID, l.Path, l.Snapshot, l.Kind, l.PasswordHash, l.Expires, l.Remaining, l.Owner, l.Library, headVersion)
	return requireAffectedRow(res, err, ErrHeadConflict)
}

func (s *Store) LookupLink(ctx context.Context, id string, now time.Time) (PublicLink, error) {
	var l PublicLink
	err := s.db.QueryRowContext(ctx, `SELECT p.id,p.owner,p.library,p.path,p.snapshot,p.kind,p.password_hash,p.expires,p.remaining FROM public_links p JOIN libraries l ON p.owner=l.owner_user_id AND p.library=l.id WHERE p.id=$1 AND l.deleted_until=0 AND p.expires>$2 AND p.remaining>0`, id, now.Unix()).Scan(&l.ID, &l.Owner, &l.Library, &l.Path, &l.Snapshot, &l.Kind, &l.PasswordHash, &l.Expires, &l.Remaining)
	if errors.Is(err, sql.ErrNoRows) {
		return l, ErrLibraryNotFound
	}
	return l, err
}
func (s *Store) UserLinks(ctx context.Context, owner string) ([]PublicLink, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT p.id,p.library,l.name,p.path,p.snapshot,p.kind,p.expires,p.remaining,p.views,p.downloads,p.last_viewed
		FROM public_links p JOIN libraries l ON p.owner=l.owner_user_id AND p.library=l.id
		WHERE p.owner=$1 ORDER BY p.expires DESC,p.id`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var links []PublicLink
	for rows.Next() {
		var l PublicLink
		if err := rows.Scan(&l.ID, &l.Library, &l.LibraryName, &l.Path, &l.Snapshot, &l.Kind, &l.Expires, &l.Remaining, &l.Views, &l.Downloads, &l.LastViewed); err != nil {
			return nil, err
		}
		l.Expired = l.Expires <= time.Now().Unix() || l.Remaining == 0
		links = append(links, l)
	}
	return links, rows.Err()
}

func (s *Store) RecordLinkAccess(ctx context.Context, id string, download bool, now time.Time) error {
	_, err := s.execMetadataWrite(ctx, `UPDATE public_links SET views=views+$1, downloads=downloads+$2,
		last_viewed=CASE WHEN last_viewed<$3 THEN $3 ELSE last_viewed END WHERE id=$4`,
		metadataFlag(!download), metadataFlag(download), now.Unix(), id)
	return err
}

func (s *Store) ActiveLinks(ctx context.Context, owner, lib, target string, now time.Time) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM public_links WHERE owner=$1 AND library=$2 AND path=$3 AND expires>$4 AND remaining>0`, owner, lib, target, now.Unix()).Scan(&count)
	return count, err
}

func (s *Store) SetLinkExpiry(ctx context.Context, owner, id string, expires int64) error {
	res, err := s.execMetadataWrite(ctx, `UPDATE public_links SET expires=$1 WHERE owner=$2 AND id=$3 AND remaining>0`, expires, owner, id)
	return requireAffectedRow(res, err, ErrLibraryNotFound)
}

func (s *Store) RevokeLink(ctx context.Context, owner, id string) error {
	_, err := s.execMetadataWrite(ctx, `DELETE FROM public_links WHERE owner=$1 AND id=$2`, owner, id)
	return err
}

// A deleted path must not inherit the old link if someone later reuses its name.
// Walk the comparatively few saved paths once even for a large batch deletion.
func removePathLinks(ctx context.Context, tx *sql.Tx, owner, lib string, removed []string) error {
	gone := make(map[string]bool, len(removed))
	for _, p := range removed {
		gone[p] = true
	}
	rows, err := tx.QueryContext(ctx, `SELECT path FROM public_links WHERE owner=$1 AND library=$2 UNION SELECT path FROM file_marks WHERE owner=$1 AND library=$2`, owner, lib)
	if err != nil {
		return err
	}
	defer rows.Close()
	var discard []string
	for rows.Next() {
		var saved string
		if err := rows.Scan(&saved); err != nil {
			return err
		}
		for current := saved; current != "."; current = path.Dir(current) {
			if gone[current] {
				discard = append(discard, saved)
				break
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, p := range discard {
		if _, err := tx.ExecContext(ctx, `DELETE FROM public_links WHERE owner=$1 AND library=$2 AND path=$3`, owner, lib, p); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM file_marks WHERE owner=$1 AND library=$2 AND path=$3`, owner, lib, p); err != nil {
			return err
		}
	}
	return nil
}

type FileMark struct {
	Library, Name, Path, Appearance string
	Favorite                        bool
	Visited                         int64
}

func (s *Store) FileMarks(ctx context.Context, owner, lib string) ([]FileMark, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT m.library,l.name,m.path,m.favorite,m.visited,m.appearance FROM file_marks m JOIN libraries l ON l.id=m.library AND l.owner_user_id=m.owner WHERE m.owner=$1 AND l.deleted_until=0 AND ($2='' OR m.library=$2) ORDER BY m.visited DESC,m.path`, owner, lib)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	marks := []FileMark{}
	for rows.Next() {
		var m FileMark
		if err := rows.Scan(&m.Library, &m.Name, &m.Path, &m.Favorite, &m.Visited, &m.Appearance); err != nil {
			return nil, err
		}
		marks = append(marks, m)
	}
	return marks, rows.Err()
}

func (s *Store) SetFolderAppearance(ctx context.Context, l Library, target, appearance string) error {
	tx, err := beginMetadataWrite(ctx, s.db)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO file_marks(owner,library,path,appearance)
		SELECT owner_user_id,id,$1,$2 FROM libraries WHERE owner_user_id=$3 AND id=$4 AND head_version=$5 AND deleted_until=0
		ON CONFLICT(owner,library,path) DO UPDATE SET appearance=excluded.appearance`, target, appearance, l.OwnerUserID, l.ID, l.HeadVersion)
	if err := requireAffectedRow(res, err, ErrHeadConflict); err != nil {
		return err
	}
	if appearance == "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM file_marks WHERE owner=$1 AND library=$2 AND path=$3 AND favorite=0 AND visited=0`, l.OwnerUserID, l.ID, target); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) MarkFile(ctx context.Context, owner, lib, path string, favorite *bool, now time.Time) error {
	if favorite != nil {
		if *favorite {
			_, err := s.execMetadataWrite(ctx, `INSERT INTO file_marks(owner,library,path,favorite) VALUES($1,$2,$3,1) ON CONFLICT(owner,library,path) DO UPDATE SET favorite=1`, owner, lib, path)
			return err
		}
		tx, err := beginMetadataWrite(ctx, s.db)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err = tx.ExecContext(ctx, `UPDATE file_marks SET favorite=0 WHERE owner=$1 AND library=$2 AND path=$3`, owner, lib, path); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM file_marks WHERE owner=$1 AND library=$2 AND path=$3 AND visited=0 AND appearance=''`, owner, lib, path); err != nil {
			return err
		}
		return tx.Commit()
	}
	tx, err := beginMetadataWrite(ctx, s.db)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `INSERT INTO file_marks(owner,library,path,visited) VALUES($1,$2,$3,$4) ON CONFLICT(owner,library,path) DO UPDATE SET visited=excluded.visited`, owner, lib, path, now.UnixMilli()); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM file_marks WHERE owner=$1 AND library=$2 AND favorite=0 AND appearance='' AND path NOT IN (SELECT path FROM file_marks WHERE owner=$1 AND library=$2 ORDER BY visited DESC,path LIMIT 100)`, owner, lib); err != nil {
		return err
	}
	return tx.Commit()
}
