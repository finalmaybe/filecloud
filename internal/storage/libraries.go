package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"golang.org/x/text/unicode/norm"
)

var (
	// ErrLibraryExists reports a canonical name conflict for one owner.
	ErrLibraryExists = errors.New("library already exists")
	// ErrLibraryObjectConflict reports an idempotent create with a different name.
	ErrLibraryObjectConflict = errors.New("library object conflict")
	// ErrLibraryNotFound reports no library visible to the owner.
	ErrLibraryNotFound = errors.New("library not found")
	// ErrHeadConflict reports that a conditional Head update lost a race.
	ErrHeadConflict = errors.New("library head conflict")
)

// Library is one owner-isolated library control-plane record.
type Library struct {
	Retention
	ID           string
	OwnerUserID  string
	Name         string
	HeadCommitID *string
	HeadVersion  int64
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// CanonicalLibraryName returns the NFC display form and uniqueness key.
func CanonicalLibraryName(name string) (display, key string) {
	display = norm.NFC.String(name)
	return display, display
}

// CreateLibrary creates a library or recognizes an idempotent replay.
func (s *Store) CreateLibrary(ctx context.Context, library Library, now time.Time) (ret Library, created bool, retErr error) {
	display, key := CanonicalLibraryName(library.Name)
	timestamp := formatTime(now)
	tx, err := beginMetadataWrite(ctx, s.db)
	if err != nil {
		return Library{}, false, fmt.Errorf("begin create library: %w", err)
	}
	defer func() {
		if retErr == nil {
			return
		}
		if rollbackErr := tx.Rollback(); !errors.Is(rollbackErr, sql.ErrTxDone) {
			retErr = errors.Join(retErr, rollbackErr)
		}
	}()

	// This write also covers the owner/name key: the name check runs under the
	// same writer serialization as the INSERT, without swallowing other conflicts.
	result, err := tx.ExecContext(ctx, `
		INSERT INTO libraries(id, owner_user_id, name, name_key, created_at, updated_at, trash_days, history_days)
		SELECT $1, $2, $3, $4, $5, $5, $6, $7
		WHERE NOT EXISTS (SELECT 1 FROM libraries WHERE owner_user_id = $2 AND name_key = $4)
		ON CONFLICT(owner_user_id, id) DO NOTHING`,
		library.ID, library.OwnerUserID, s.metadataName(display), s.metadataName(key), timestamp, library.TrashDays, library.HistoryDays)
	if err != nil {
		return Library{}, false, fmt.Errorf("create library: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return Library{}, false, fmt.Errorf("read create library result: %w", err)
	}
	if changed == 1 {
		if err := tx.Commit(); err != nil {
			return Library{}, false, fmt.Errorf("commit create library: %w", err)
		}
		library.Name = display
		library.CreatedAt = now.UTC()
		library.UpdatedAt = now.UTC()
		return library, true, nil
	}

	existing, err := scanLibrary(tx.QueryRowContext(ctx, `
		SELECT id, owner_user_id, name, head_commit_id, head_version, created_at, updated_at
		, trash_days, history_days FROM libraries WHERE owner_user_id = $1 AND id = $2 AND deleted_until=0`, library.OwnerUserID, library.ID))
	if err == nil {
		if existing.Name != display {
			return Library{}, false, ErrLibraryObjectConflict
		}
		if err := tx.Commit(); err != nil {
			return Library{}, false, fmt.Errorf("commit replayed library: %w", err)
		}
		return existing, false, nil
	}
	if !errors.Is(err, ErrLibraryNotFound) {
		return Library{}, false, err
	}
	return Library{}, false, ErrLibraryExists
}

// GetLibrary returns one library only when it belongs to ownerUserID.
func (s *Store) GetLibrary(ctx context.Context, ownerUserID, libraryID string) (Library, error) {
	return scanLibrary(s.db.QueryRowContext(ctx, `
		SELECT id, owner_user_id, name, head_commit_id, head_version, created_at, updated_at
		, trash_days, history_days FROM libraries WHERE owner_user_id = $1 AND id = $2 AND deleted_until=0`, ownerUserID, libraryID))
}

// IsCommitPublished reports whether commitID is reachable from a successfully published Head.
func (s *Store) IsCommitPublished(ctx context.Context, ownerUserID, libraryID, commitID string) (bool, error) {
	var published bool
	err := s.db.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM published_commits
			WHERE owner_user_id = $1 AND library_id = $2 AND commit_id = $3
		)`, ownerUserID, libraryID, commitID).Scan(&published)
	if err != nil {
		return false, fmt.Errorf("query published commit: %w", err)
	}
	return published, nil
}

// GetPublishedCommitRole returns the proven history role of commitID.
func (s *Store) GetPublishedCommitRole(ctx context.Context, ownerUserID, libraryID, commitID string) (PublishedCommitRole, bool, error) {
	var role PublishedCommitRole
	err := s.db.QueryRowContext(ctx, `
		SELECT roles.commit_id, roles.role, roles.mainline_commit_id
		FROM published_commit_roles AS roles
		JOIN published_commits AS published
		  ON published.owner_user_id = roles.owner_user_id
		 AND published.library_id = roles.library_id
		 AND published.commit_id = roles.commit_id
		JOIN libraries l ON l.owner_user_id=roles.owner_user_id AND l.id=roles.library_id AND l.deleted_until=0
		WHERE roles.owner_user_id = $1 AND roles.library_id = $2 AND roles.commit_id = $3`, ownerUserID, libraryID, commitID).
		Scan(&role.CommitID, &role.Role, &role.MainlineCommitID)
	if errors.Is(err, sql.ErrNoRows) {
		return PublishedCommitRole{}, false, nil
	}
	if err != nil {
		return PublishedCommitRole{}, false, fmt.Errorf("query published commit role: %w", err)
	}
	return role, true, nil
}

// UpdateLibraryHead atomically advances Head and records its newly published ancestry.
func (s *Store) UpdateLibraryHead(ctx context.Context, ownerUserID, libraryID string, expectedHead *string, expectedVersion int64, commitID string, introducedCommitIDs []string, now time.Time) (Library, error) {
	roles := make([]PublishedCommitRole, 0, len(introducedCommitIDs)+1)
	roles = append(roles, PublishedCommitRole{CommitID: commitID, Role: _publishedRoleMainline, MainlineCommitID: commitID})
	for _, id := range introducedCommitIDs {
		if id == commitID {
			continue
		}
		roles = append(roles, PublishedCommitRole{CommitID: id, Role: _publishedRoleMergeSource, MainlineCommitID: commitID})
	}
	return s.UpdateLibraryHeadWithRoles(ctx, ownerUserID, libraryID, expectedHead, expectedVersion, commitID, roles, now)
}

// UpdateLibraryHeadWithRoles atomically advances Head and records the supplied history roles.
func (s *Store) UpdateLibraryHeadWithRoles(ctx context.Context, ownerUserID, libraryID string, expectedHead *string, expectedVersion int64, commitID string, roles []PublishedCommitRole, now time.Time) (Library, error) {
	return s.PublishHead(ctx, ownerUserID, libraryID, expectedHead, expectedVersion, commitID, roles, now, HeadChange{})
}

// PublishHead commits the new Head and its recycle-bin changes in the same transaction.
func (s *Store) PublishHead(ctx context.Context, ownerUserID, libraryID string, expectedHead *string, expectedVersion int64, commitID string, roles []PublishedCommitRole, now time.Time, change HeadChange) (ret Library, retErr error) {
	done := s.UseLibrary(ownerUserID, libraryID)
	defer done()
	tx, err := beginMetadataWrite(ctx, s.db)
	if err != nil {
		return Library{}, fmt.Errorf("begin update library head: %w", err)
	}
	defer func() {
		if retErr == nil {
			return
		}
		if rollbackErr := tx.Rollback(); !errors.Is(rollbackErr, sql.ErrTxDone) {
			retErr = errors.Join(retErr, rollbackErr)
		}
	}()

	result, err := tx.ExecContext(ctx, `
		UPDATE libraries
		SET head_commit_id = $1, head_version = head_version + 1, updated_at = $2
		WHERE owner_user_id = $3 AND id = $4 AND head_version = $5 AND deleted_until=0
		  AND head_commit_id IS NOT DISTINCT FROM $6`,
		commitID, formatTime(now), ownerUserID, libraryID, expectedVersion, expectedHead)
	if err != nil {
		return Library{}, fmt.Errorf("update library head: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return Library{}, fmt.Errorf("read update library head result: %w", err)
	}
	if changed != 1 {
		return Library{}, ErrHeadConflict
	}
	if change.Collection != "" {
		res, err := tx.ExecContext(ctx, `UPDATE public_links SET remaining=remaining-1 WHERE id=$1 AND owner=$2 AND library=$3 AND kind='Collect' AND remaining>0 AND expires>$4`, change.Collection, ownerUserID, libraryID, now.Unix())
		if err := requireAffectedRow(res, err, ErrLibraryNotFound); err != nil {
			return Library{}, err
		}
	}
	if err := change.DAV.apply(ctx, tx, ownerUserID, libraryID, now); err != nil {
		return Library{}, err
	}
	seenRoles := make(map[string]struct{}, len(roles))
	candidateRoleFound := false
	for _, role := range roles {
		if role.CommitID == "" || role.MainlineCommitID == "" || (role.Role != _publishedRoleMainline && role.Role != _publishedRoleMergeSource) {
			return Library{}, errors.New("invalid published commit role")
		}
		if _, exists := seenRoles[role.CommitID]; exists {
			return Library{}, errors.New("duplicate published commit role")
		}
		seenRoles[role.CommitID] = struct{}{}
		if role.CommitID == commitID {
			if role.Role != _publishedRoleMainline || role.MainlineCommitID != commitID {
				return Library{}, errors.New("candidate published commit role is invalid")
			}
			candidateRoleFound = true
		} else if role.Role != _publishedRoleMergeSource || role.MainlineCommitID != commitID {
			return Library{}, errors.New("introduced published commit role is invalid")
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO published_commits(owner_user_id, library_id, commit_id, published_at)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT(owner_user_id, library_id, commit_id) DO NOTHING`, ownerUserID, libraryID, role.CommitID, now.Unix()); err != nil {
			return Library{}, fmt.Errorf("record published commit: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO published_commit_roles(owner_user_id, library_id, commit_id, role, mainline_commit_id)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT(owner_user_id, library_id, commit_id) DO NOTHING`,
			ownerUserID, libraryID, role.CommitID, role.Role, role.MainlineCommitID); err != nil {
			return Library{}, fmt.Errorf("record published commit role: %w", err)
		}
		var existing PublishedCommitRole
		if err := tx.QueryRowContext(ctx, `
			SELECT commit_id, role, mainline_commit_id
			FROM published_commit_roles
			WHERE owner_user_id = $1 AND library_id = $2 AND commit_id = $3`, ownerUserID, libraryID, role.CommitID).
			Scan(&existing.CommitID, &existing.Role, &existing.MainlineCommitID); err != nil {
			return Library{}, fmt.Errorf("verify published commit role: %w", err)
		}
		if existing != role {
			return Library{}, errors.New("published commit role conflict")
		}
	}
	if !candidateRoleFound {
		return Library{}, errors.New("candidate published commit role is missing")
	}
	for _, t := range change.Removed {
		if t.Kind != "Version" {
			change.Unlinked = append(change.Unlinked, t.Path)
		}
		if err := insertTrash(ctx, tx, ownerUserID, libraryID, t, now); err != nil {
			return Library{}, err
		}
	}
	if len(change.Unlinked) > 0 {
		if err := removePathLinks(ctx, tx, ownerUserID, libraryID, change.Unlinked); err != nil {
			return Library{}, err
		}
	}
	if err := consumeTrash(ctx, tx, ownerUserID, libraryID, change.Restored, now); err != nil {
		return Library{}, err
	}
	ret, err = scanLibrary(tx.QueryRowContext(ctx, `
		SELECT id, owner_user_id, name, head_commit_id, head_version, created_at, updated_at
		, trash_days, history_days FROM libraries WHERE owner_user_id = $1 AND id = $2`, ownerUserID, libraryID))
	if err != nil {
		return Library{}, err
	}
	scope := headChangeScope{ownerUserID, libraryID}
	if err := tx.Commit(); err != nil {
		if isPostgresMetadata(s.db) && postgresCommitOutcomeUnknown(err) {
			s.headChanges.notify(scope) // Invalidate the observation, not the publication result.
		}
		return Library{}, fmt.Errorf("commit update library head: %w", err)
	}
	s.headChanges.notify(scope)
	s.wakeIndex()
	return ret, nil
}

// ListLibraries returns libraries after the exclusive cursor in stable order.
func (s *Store) ListLibraries(ctx context.Context, ownerUserID string, cursorTime time.Time, cursorID string, limit int) (ret []Library, retErr error) {
	cursor := ""
	if !cursorTime.IsZero() {
		cursor = formatTime(cursorTime)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, owner_user_id, name, head_commit_id, head_version, created_at, updated_at
		, trash_days, history_days FROM libraries
		WHERE owner_user_id = $1 AND deleted_until=0 AND ($2 = '' OR created_at > $2 OR (created_at = $2 AND id > $3))
		ORDER BY created_at, id
		LIMIT $4`, ownerUserID, cursor, cursorID, limit)
	if err != nil {
		return nil, fmt.Errorf("list libraries: %w", err)
	}
	defer func() {
		retErr = errors.Join(retErr, rows.Close())
	}()
	libraries := make([]Library, 0, limit)
	for rows.Next() {
		library, err := scanLibrary(rows)
		if err != nil {
			return nil, err
		}
		libraries = append(libraries, library)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate libraries: %w", err)
	}
	return libraries, nil
}

type libraryScanner interface {
	Scan(...any) error
}

func scanLibrary(scanner libraryScanner) (Library, error) {
	var library Library
	var head sql.NullString
	var createdAt, updatedAt string
	if err := scanner.Scan(&library.ID, &library.OwnerUserID, &library.Name, &head, &library.HeadVersion, &createdAt, &updatedAt, &library.TrashDays, &library.HistoryDays); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Library{}, ErrLibraryNotFound
		}
		return Library{}, fmt.Errorf("scan library: %w", err)
	}
	if head.Valid {
		library.HeadCommitID = new(head.String)
	}
	var err error
	library.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return Library{}, fmt.Errorf("parse library created time: %w", err)
	}
	library.UpdatedAt, err = time.Parse(time.RFC3339Nano, updatedAt)
	if err != nil {
		return Library{}, fmt.Errorf("parse library updated time: %w", err)
	}
	return library, nil
}
