package clientapp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/mingming-cn/filecloud/internal/cliconfig"
)

type statusDeletion struct {
	Deleted, Tracked int64
	UndoStarted      bool `json:",omitempty"`
}

type statusConfirmation struct{ Kind, CandidatePrefix string }

type statusRestore struct {
	SourceCommit, SourcePath, Candidate            string
	Created, Updated, Replaced, Removed, Preserved int64
}

type libraryStatus struct {
	Confirmation *statusConfirmation `json:",omitempty"`
	LibraryID    string              `json:"LibraryId"`
	Worktree     string
	SyncBase     string
	Pending      string
	Deletion     *statusDeletion `json:",omitempty"`
	DeletionPage *deletionPage   `json:",omitempty"`
	Restore      *statusRestore  `json:",omitempty"`
	NextCommand  []string        `json:",omitempty"`
}

func runLibraryStatus(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := cliconfig.NewFlagSet("library status", stderr)
	clientDir := flags.String("client-dir", "", "Filecloud client state directory")
	worktree := flags.String("worktree", "", "Bound worktree directory")
	prefix := flags.String("deletion-paths", "", "List deleted paths for this 12-character pending candidate prefix")
	offset := flags.Int64("offset", 0, "Deletion list page offset from the previous NextOffset")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *clientDir == "" || *worktree == "" || flags.NArg() != 0 {
		return errors.New("usage: filecloud-client library status --client-dir path --worktree path")
	}
	if *prefix != "" && (len(*prefix) != deleteCandidatePrefixLen || !isLowerHex(*prefix)) || *offset < 0 || *offset%deletionPageSize != 0 || *offset != 0 && *prefix == "" {
		return errors.New("--deletion-paths requires a 12-character lowercase hex prefix; use the returned NextOffset for --offset")
	}
	dir, err := canonicalStateDir(*clientDir)
	if err != nil {
		return err
	}
	path, err := canonicalExistingPath(*worktree)
	if errors.Is(err, os.ErrNotExist) {
		// A missing folder still has a binding and may have pending work.
		path, err = canonicalUnbindPath(*worktree)
	}
	if err != nil {
		return err
	}
	status, err := readLibraryStatus(ctx, dir, path, *prefix, *offset)
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(status)
}

func readLibraryStatus(ctx context.Context, dir, path, prefix string, offset int64) (_ libraryStatus, retErr error) {
	databasePath := filepath.Join(dir, _clientDatabaseName)
	if _, err := os.Stat(databasePath); errors.Is(err, os.ErrNotExist) {
		return libraryStatus{}, errors.New("worktree is not bound: client database does not exist")
	} else if err != nil {
		return libraryStatus{}, err
	}
	db, err := openClientDB(databasePath, true)
	if err != nil {
		return libraryStatus{}, err
	}
	defer func() { retErr = errors.Join(retErr, db.Close()) }()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return libraryStatus{}, err
	}
	defer tx.Rollback()
	binding := clientBinding{Worktree: path}
	var checkout bool
	err = tx.QueryRowContext(ctx, `SELECT library_id, user_id, device_id, sync_base_commit, sync_base_root, head_etag,
		EXISTS(SELECT 1 FROM pending_checkouts WHERE worktree = bindings.worktree)
		FROM bindings WHERE worktree = ?`, path).Scan(&binding.LibraryID, &binding.UserID, &binding.DeviceID,
		&binding.SyncBase, &binding.SyncBaseRoot, &binding.HeadETag, &checkout)
	if errors.Is(err, sql.ErrNoRows) {
		return libraryStatus{}, errors.New("worktree is not bound")
	}
	if err != nil {
		return libraryStatus{}, fmt.Errorf("read client binding: %w", err)
	}
	status := libraryStatus{LibraryID: binding.LibraryID, Worktree: path, SyncBase: binding.SyncBase}
	next := []string{"filecloud-client", "library", "sync", "--client-dir", dir, "--worktree", path}
	if checkout {
		if prefix != "" {
			return libraryStatus{}, staleSyncCandidate("deletion candidate is no longer pending")
		}
		status.Pending, status.NextCommand = "checkout", next
		return status, nil
	}
	pending, err := loadPendingPublication(ctx, tx, binding)
	if err != nil {
		return libraryStatus{}, err
	}
	switch p := pending.(type) {
	case nil:
		status.Pending = "none"
	case _syncPublicationState:
		status.Pending, status.NextCommand = "sync", next
		if p.RequiresDeleteConfirmation && !p.DeleteConfirmed {
			status.Pending = "delete-confirmation"
			status.Confirmation = &statusConfirmation{"delete", p.CandidateCommit[:deleteCandidatePrefixLen]}
			status.Deletion = &statusDeletion{Deleted: p.DeletionCount, Tracked: p.TrackedCount}
			var hasUndoTable bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='sync_deletion_undos')`).Scan(&hasUndoTable); err != nil {
				return libraryStatus{}, err
			}
			if hasUndoTable {
				status.Deletion.UndoStarted, err = deletionUndoActive(ctx, tx, path)
				if err != nil {
					return libraryStatus{}, err
				}
			}
			if status.Deletion.UndoStarted {
				next[2] = "undo-deletion"
				status.NextCommand = append(next, "--candidate", status.Confirmation.CandidatePrefix)
			} else {
				status.NextCommand = append(next, "--confirm-delete", status.Confirmation.CandidatePrefix)
			}
		}
	case _restorePublicationState:
		status.Pending, status.NextCommand = "restore", next
		if !p.RestoreConfirmed {
			status.Pending = "restore-confirmation"
			status.Restore = &statusRestore{p.SourceCommit, p.SourcePath, p.CandidateCommit[:deleteCandidatePrefixLen], p.CreatedCount, p.UpdatedCount, p.TypeReplacementCount, p.RemovedDescendantCount, p.PreservedCurrentOnlyCount}
			status.Confirmation = &statusConfirmation{"restore", p.CandidateCommit[:deleteCandidatePrefixLen]}
			next[2] = "restore"
			status.NextCommand = append(next, "--confirm", p.CandidateCommit[:deleteCandidatePrefixLen])
		}
	default:
		return libraryStatus{}, errors.New("unsupported pending publication")
	}
	if prefix != "" {
		if status.Deletion == nil || status.Confirmation.CandidatePrefix != prefix {
			return libraryStatus{}, staleSyncCandidate("deletion candidate changed; review the current status")
		}
		status.DeletionPage, err = readDeletionPage(ctx, tx, path, offset, status.Deletion.Deleted)
		if err != nil {
			return libraryStatus{}, err
		}
	}
	return status, nil
}
