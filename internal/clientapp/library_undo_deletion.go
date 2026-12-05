package clientapp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/mingming-cn/filecloud/internal/cliconfig"
	"github.com/mingming-cn/filecloud/internal/fscompat"
	"github.com/mingming-cn/filecloud/internal/object"
)

const deletionUndoSchema = `CREATE TABLE sync_deletion_undos (
 worktree TEXT PRIMARY KEY NOT NULL REFERENCES bindings(worktree) ON DELETE CASCADE,
 candidate TEXT NOT NULL, source_commit TEXT NOT NULL)`

var (
	errUndoInProgress    = errors.New("deletion recovery is in progress; resume library undo-deletion for this candidate")
	errUndoListMissing   = errors.New("the old candidate has no deletion list; recheck without confirming first")
	errUndoSourceMissing = errors.New("a listed path is not in the current cloud snapshot")
	errUndoOccupied      = errors.New("a local path conflicts with the cloud item; move it aside and retry")
)

func validateDeletionUndoSchema(ctx context.Context, db clientSchemaQuerier) error {
	var schema string
	if err := db.QueryRowContext(ctx, `SELECT sql FROM sqlite_schema WHERE type='table' AND name='sync_deletion_undos'`).Scan(&schema); err != nil || canonicalSQLiteSQL(schema) != canonicalSQLiteSQL(deletionUndoSchema) {
		return errors.Join(errors.New("invalid sync deletion undo schema"), err)
	}
	return nil
}

func deletionUndoActive(ctx context.Context, db clientSchemaQuerier, worktree string) (active bool, err error) {
	err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sync_deletion_undos WHERE worktree=?)`, worktree).Scan(&active)
	return active, err
}

func runUndoDeletion(ctx context.Context, args []string, out, stderr io.Writer, config libraryClientConfig) (retErr error) {
	flags := cliconfig.NewFlagSet("library undo-deletion", stderr)
	dir := flags.String("client-dir", "", "Filecloud client state directory")
	worktree := flags.String("worktree", "", "Bound worktree directory")
	prefix := flags.String("candidate", "", "12-character pending deletion candidate prefix")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *dir == "" || *worktree == "" || len(*prefix) != deleteCandidatePrefixLen || !isLowerHex(*prefix) || flags.NArg() != 0 {
		return errors.New("usage: filecloud-client library undo-deletion --client-dir path --worktree path --candidate 12-hex-prefix")
	}
	s, err := openLockedBoundWorktreeSession(ctx, *dir, *worktree, config)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, s.Close()) }()
	current, err := loadPendingPublication(ctx, s.db, s.binding)
	if err != nil {
		return err
	}
	p, ok := current.(_syncPublicationState)
	if !ok || !p.RequiresDeleteConfirmation || p.DeleteConfirmed || !strings.HasPrefix(p.CandidateCommit, *prefix) {
		return _errWrongDeletePrefix
	}
	checkout, err := loadPendingCheckout(ctx, s.db, s.binding.ServerURL, s.binding.LibraryID, s.binding.Worktree)
	if err != nil {
		return err
	}
	if checkout != nil {
		return errors.New("checkout already pending")
	}
	options := s.bindOptions()
	options.cacheRoot, err = openVerifiedCacheRoot(s.clientDir)
	if err != nil {
		return err
	}
	defer options.cacheRoot.Close()
	if err := s.undoDeletion(ctx, options, p); err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(struct{ Recovered bool }{true})
}

func (s *_lockedBoundWorktreeSession) undoDeletion(ctx context.Context, options bindOptions, p _syncPublicationState) error {
	var candidate, source string
	err := s.db.QueryRowContext(ctx, `SELECT candidate,source_commit FROM sync_deletion_undos WHERE worktree=?`, options.worktree).Scan(&candidate, &source)
	starting := errors.Is(err, sql.ErrNoRows)
	if starting {
		head, err := getRemoteHead(ctx, options.base, options.libraryID, options.token)
		if err != nil {
			return err
		}
		if head.CommitID == nil {
			return errUndoSourceMissing
		}
		source = *head.CommitID
	} else if err != nil {
		return err
	} else if candidate != p.CandidateCommit {
		return _errWrongDeletePrefix
	}
	commit, err := downloadTargetCommit(ctx, options, source, s.binding.UserID)
	if err != nil {
		return err
	}
	targets, err := s.deletionUndoTargets(ctx, options, commit.Root, p)
	if err != nil {
		return err
	}
	if starting {
		if err := prepareDeletionUndo(ctx, options, targets); err != nil {
			return err
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, `INSERT INTO sync_deletion_undos(worktree,candidate,source_commit) VALUES(?,?,?)`, options.worktree, p.CandidateCommit, source); err != nil {
			return err
		}
		if err := saveCheckoutPathsWith(ctx, tx, options.worktree, targets); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	if err := recoverFSActions(ctx, s.db, options.worktree, s.root, s.config.fsActionFault); err != nil {
		return err
	}
	touchedDirs := make(map[string]bool)
	for _, target := range targets {
		installed, err := s.restoreDeletionPath(ctx, options, target)
		if err != nil {
			return fmt.Errorf("restore %q: %w", target.path, err)
		}
		if installed {
			parent, _ := splitFSActionPath(target.path)
			touchedDirs[parent] = true
			if target.kind == "Directory" {
				touchedDirs[target.path] = true
			}
		}
	}
	for _, dir := range slices.Backward(targets) {
		if !touchedDirs[dir.path] {
			continue
		}
		if err := setCheckoutMtime(ctx, s.db, options, dir, s.config); err != nil {
			return err
		}
	}
	if err := s.root.validateIdentity(); err != nil {
		return err
	}
	return s.finishDeletionUndo(ctx, p)
}

func (s *_lockedBoundWorktreeSession) finishDeletionUndo(ctx context.Context, p _syncPublicationState) error {
	worktree := s.binding.Worktree
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := assertNoIncompletePreBase(ctx, tx, worktree); err != nil {
		return err
	}
	if err := _deletePendingPublication(ctx, tx, worktree, p, "deletion candidate changed during recovery"); err != nil {
		return err
	}
	for _, query := range []string{
		`DELETE FROM checkout_paths WHERE worktree=?`,
		`DELETE FROM fs_actions WHERE worktree=? AND state='completed' AND origin_action_id IS NOT NULL`,
		`DELETE FROM fs_actions WHERE worktree=? AND state='completed'`,
		`DELETE FROM sync_deletion_undos WHERE worktree=?`,
	} {
		if _, err := tx.ExecContext(ctx, query, worktree); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Resolve exactly the reviewed paths in one immutable cloud tree, including only
// the ancestor directories needed to reach them. Do not check out the whole Head.
func (s *_lockedBoundWorktreeSession) deletionUndoTargets(ctx context.Context, options bindOptions, root string, p _syncPublicationState) ([]checkoutPath, error) {
	planner, err := newRestorePlanner(restorePlanInput{
		SourceRoot: root, CurrentRoot: root, SourcePath: ".",
		Load: func(kind, id string) ([]byte, error) { return cachedRemoteObject(ctx, options, kind, id) },
	})
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var targets []checkoutPath
	for offset := int64(0); ; {
		page, err := readDeletionPage(ctx, s.db, options.worktree, offset, p.DeletionCount)
		if err != nil {
			return nil, err
		}
		if page.Paths == nil {
			return nil, errUndoListMissing
		}
		for _, path := range page.Paths {
			if path == "." || !object.ValidPath(path) {
				return nil, errors.New("invalid deletion list path")
			}
			parts := restorePathParts(path)
			for i := range parts {
				name := strings.Join(parts[:i+1], "/")
				if seen[name] {
					continue
				}
				seen[name] = true
				node, err := planner.resolvePath(root, parts[:i+1])
				if errors.Is(err, _errRestoreSourcePathNotFound) {
					return nil, fmt.Errorf("%q: %w", name, errUndoSourceMissing)
				}
				if err != nil {
					return nil, err
				}
				v := checkoutPath{path: name, kind: node.kind, id: node.id, mtime: node.mtime}
				if node.kind == "File" {
					v.size = planner.files[node.id].Size
				}
				targets = append(targets, v)
			}
		}
		if page.NextOffset == 0 {
			break
		}
		offset = page.NextOffset
	}
	return targets, nil
}

// Fetch the missing content before committing to local changes. An interrupted
// installation can then resume from the verified cache, even if Head advances.
func prepareDeletionUndo(ctx context.Context, options bindOptions, targets []checkoutPath) error {
	for _, v := range targets {
		parentPath, name := splitFSActionPath(v.path)
		parent, err := openFSActionParent(options.worktreeRoot, parentPath, 0, 0)
		if err == nil {
			stat, statErr := statAt(parent, name)
			if err := parent.Close(); err != nil {
				return err
			}
			if statErr == nil {
				if uint64(stat.Dev) != options.worktreeRoot.device || v.kind == "Directory" && stat.Mode&fscompat.S_IFMT != fscompat.S_IFDIR || v.kind == "File" && stat.Mode&fscompat.S_IFMT != fscompat.S_IFREG {
					return fmt.Errorf("%q: %w", v.path, errUndoOccupied)
				}
				continue
			}
			err = statErr
		}
		if !errors.Is(err, fscompat.ENOENT) {
			return fmt.Errorf("inspect %q: %w", v.path, err)
		}
		if v.kind != "File" {
			continue
		}
		metadata, err := cachedRemoteObject(ctx, options, "files", v.id)
		if err != nil {
			return err
		}
		file, err := object.VerifyFile(metadata, v.id)
		if err != nil {
			return err
		}
		for index, id := range file.Blocks {
			block, err := cachedRemoteBlock(ctx, options, id)
			if err != nil {
				return err
			}
			if int64(len(block)) != min(int64(object.MaxBlockSize), file.Size-int64(index)*object.MaxBlockSize) {
				return errors.New("deletion recovery block size mismatch")
			}
		}
	}
	return nil
}

// Adopt existing directories as pinned parents and leave existing files alone.
// Missing paths use checkout's journal, verified blocks and no-replace install.
func (s *_lockedBoundWorktreeSession) restoreDeletionPath(ctx context.Context, options bindOptions, v checkoutPath) (bool, error) {
	parent, name, err := openCheckoutParent(s.root, v.path, checkoutParentVerifier(ctx, s.db, options.worktree))
	if err != nil {
		return false, err
	}
	defer parent.Close()
	stat, statErr := statAt(parent, name)
	if statErr != nil && !errors.Is(statErr, fscompat.ENOENT) {
		return false, statErr
	}
	temp, dev, ino, _, err := checkoutTempRecord(ctx, s.db, options.worktree, v.path)
	if err != nil {
		return false, err
	}
	if statErr == nil {
		if uint64(stat.Dev) != s.root.device {
			return false, errUndoOccupied
		}
		if v.kind == "Directory" && stat.Mode&fscompat.S_IFMT == fscompat.S_IFDIR {
			if temp == "" {
				return false, adoptRetainedCheckoutDirectory(ctx, s.db, options, v, retainedCheckoutDirectory{path: v.path, device: uint64(stat.Dev), inode: stat.Ino})
			}
		} else if v.kind == "File" && stat.Mode&fscompat.S_IFMT == fscompat.S_IFREG {
			if temp == "" {
				return false, nil
			}
			completed, err := checkoutPathCompleted(ctx, s.db, options.worktree, v.path)
			if err != nil || completed {
				return completed, err
			}
			if uint64(stat.Dev) != dev || stat.Ino != ino {
				return false, errUndoOccupied
			}
		} else {
			return false, errUndoOccupied
		}
	}
	if v.kind == "Directory" {
		return true, installCheckoutDirectory(ctx, s.db, options, v, s.config)
	}
	return true, installCheckoutFile(ctx, s.db, options, v, s.config, nil)
}
