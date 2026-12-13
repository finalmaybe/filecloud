package clientapp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"

	"github.com/mingming-cn/filecloud/internal/object"
)

var (
	_errNoProtectedDeletion = errors.New("--confirm-delete requires a protected pending deletion candidate for this worktree")
	_errWrongDeletePrefix   = errors.New("--confirm-delete must exactly match the 12-character prefix of this worktree's protected candidate")
)

// A prepared candidate carries policy decisions for just the session that observed them.
type _preparedSyncPublication struct {
	session   *_lockedBoundWorktreeSession
	snapshot  worktreeSnapshot
	candidate _publicationCandidate
	deletionImpact
}

type _syncPublicationRoundOptions struct {
	scanConfig       worktreeScanConfig
	confirmDelete    string
	confirmDeleteSet bool
	budget           *_replayBudget
}

type _syncPublicationRound struct {
	*_lockedBoundWorktreeSession
	options bindOptions
	budget  *_replayBudget
}

func newSyncPublicationRound(session *_lockedBoundWorktreeSession, round _syncPublicationRoundOptions) _syncPublicationRound {
	if round.budget == nil {
		round.budget = _newReplayBudget()
	}
	options := session.bindOptions()
	options.confirmDelete, options.confirmDeleteSet = round.confirmDelete, round.confirmDeleteSet
	options.scanConfig = clonePublicationScanConfig(round.scanConfig)
	return _syncPublicationRound{_lockedBoundWorktreeSession: session, options: options, budget: round.budget}
}

func (r _syncPublicationRound) start(ctx context.Context, prepared _preparedSyncPublication) (_publicationOutcome, error) {
	if r.options.confirmDeleteSet {
		return _publicationOutcome{}, _errNoProtectedDeletion
	}
	candidate := prepared.candidate
	if candidate.CapturedRoot != prepared.snapshot.root {
		return _publicationOutcome{}, _errPublicationRequestInvalid
	}
	candidate.CapturedData = bytes.Clone(candidate.CapturedData)
	candidate.CandidateData = bytes.Clone(candidate.CandidateData)
	pending := _syncPublicationState{_publicationCandidate: candidate,
		_syncPublicationFields: prepared.fields()}
	if err := saveSyncPublication(ctx, r.db, r.binding, &pending, prepared.paths); err != nil {
		return _publicationOutcome{}, err
	}
	if pending.RequiresDeleteConfirmation {
		return _publicationOutcome{kind: _publicationOutcomeConfirmationRequired}, deletionConfirmationError(pending)
	}
	return r.upload(ctx, clonePublicationSnapshot(prepared.snapshot), pending)
}

func (r _syncPublicationRound) resumeCurrent(ctx context.Context, pending _syncPublicationState) (_publicationOutcome, error) {
	snapshot, err := scanSyncSnapshot(ctx, r.options, r.binding.SyncBaseRoot)
	if err != nil {
		return _publicationOutcome{}, fmt.Errorf("scan worktree: %w", err)
	}
	head, err := getRemoteHead(ctx, r.options.base, r.binding.LibraryID, r.options.token)
	if err != nil {
		return _publicationOutcome{}, err
	}
	if head.CommitID == nil {
		return _publicationOutcome{}, errors.New("bound library Head is empty")
	}
	return r.resume(ctx, snapshot, head, pending)
}

func clonePublicationSnapshot(snapshot worktreeSnapshot) worktreeSnapshot {
	snapshot.blocks = maps.Clone(snapshot.blocks)
	snapshot.paths = slices.Clone(snapshot.paths)
	snapshot.objects = slices.Clone(snapshot.objects)
	for index := range snapshot.objects {
		snapshot.objects[index].data = bytes.Clone(snapshot.objects[index].data)
	}
	return snapshot
}

const errLocalCandidateChanged staleSyncCandidate = "worktree changed after pending publication was created; stale candidate discarded, rerun sync"

func (r _syncPublicationRound) resume(ctx context.Context, snapshot worktreeSnapshot, head remoteHead,
	pending _syncPublicationState) (_publicationOutcome, error) {
	if r.options.confirmDeleteSet && !pending.RequiresDeleteConfirmation && !pending.LegacyRevalidationRequired {
		return _publicationOutcome{}, _errNoProtectedDeletion
	}
	if err := r.verifyPendingChain(ctx, pending); err != nil {
		return _publicationOutcome{}, err
	}
	if *head.CommitID != pending.ExpectedHead {
		published, err := remoteHistoryContains(ctx, r.options, *head.CommitID, pending.CandidateCommit, pending.ExpectedHead, r.binding.UserID, r.budget)
		if err != nil {
			return _publicationOutcome{}, err
		}
		if published {
			return r.settlePublished(ctx, snapshot, head, pending)
		}
		if err := requirePublishedCommit(ctx, r.options, r.binding, pending.ExpectedHead); err != nil {
			return _publicationOutcome{}, err
		}
		if snapshot.root == pending.CapturedRoot {
			return r.requestReplan(pending, head), nil
		}
	}
	if *head.CommitID == pending.ExpectedHead && head.ETag != pending.ExpectedETag {
		if err := refreshPendingETag(ctx, r.db, r.binding.Worktree, &pending, head.ETag); err != nil {
			return _publicationOutcome{}, err
		}
	}
	if snapshot.root != pending.CapturedRoot {
		if err := discardPendingPublication(ctx, r.db, r.binding.Worktree, pending); err != nil {
			return _publicationOutcome{}, err
		}
		message := errLocalCandidateChanged
		if pending.LegacyRevalidationRequired {
			message = "worktree changed after legacy pending publication was created; stale candidate discarded, rerun sync"
		}
		return _publicationOutcome{kind: _publicationOutcomeRerunSync}, message
	}
	var verifiedImpact *deletionImpact
	if pending.LegacyRevalidationRequired {
		impact := compareDeletionPaths(r.options.scanConfig.trackedPaths, snapshot.paths)
		if err := revalidateLegacySyncPublication(ctx, r.db, r.binding.Worktree, &pending, int64(len(impact.paths)), impact.tracked); err != nil {
			return _publicationOutcome{}, err
		}
		verifiedImpact = &impact
	}
	if pending.CandidateCommit != pending.CapturedCommit {
		rebuilt, err := _rebuildPendingMerge(ctx, r.options, r.binding, snapshot, pending, r.budget)
		if err != nil {
			return _publicationOutcome{}, fmt.Errorf("revalidate pending recursive merge: %w", err)
		}
		if rebuilt.tracked != pending.TrackedCount || int64(len(rebuilt.deletionImpact.paths)) != pending.DeletionCount {
			// Candidates created with older counting rules must be reviewed afresh.
			if err := discardPendingPublication(ctx, r.db, r.binding.Worktree, pending); err != nil {
				return _publicationOutcome{}, err
			}
			return _publicationOutcome{kind: _publicationOutcomeRerunSync}, staleSyncCandidate("deletion scope changed; rerun sync")
		}
		verifiedImpact = &rebuilt.deletionImpact
	}
	if r.options.confirmDeleteSet && r.options.confirmDelete != pending.CandidateCommit[:deleteCandidatePrefixLen] {
		return _publicationOutcome{}, _errWrongDeletePrefix
	}
	if pending.RequiresDeleteConfirmation && !pending.DeleteConfirmed {
		if !r.options.confirmDeleteSet {
			if err := r.completeDeletionList(ctx, pending, snapshot, verifiedImpact); err != nil {
				return _publicationOutcome{}, err
			}
			return _publicationOutcome{kind: _publicationOutcomeConfirmationRequired}, deletionConfirmationError(pending)
		}
		if err := confirmSyncPublication(ctx, r.db, r.binding.Worktree, &pending); err != nil {
			return _publicationOutcome{}, err
		}
	}
	return r.upload(ctx, snapshot, pending)
}

func (r _syncPublicationRound) verifyPendingChain(ctx context.Context, value _syncPublicationState) error {
	sequence := value.mergeSequence
	if len(sequence) == 0 {
		return nil
	}
	if sequence[0].id == value.CapturedCommit {
		localID := sequence[0].commit.Parents[1]
		seen := map[string]bool{value.CapturedCommit: true}
		for localID != r.binding.SyncBase {
			if seen[localID] {
				return errors.New("pending publication captured second-parent chain contains a cycle")
			}
			seen[localID] = true
			local, localErr := _budgetedRemoteCommit(ctx, r.options, localID, r.budget)
			if localErr != nil || local.AuthorUserID != r.binding.UserID || local.DeviceID != r.binding.DeviceID ||
				(len(local.Parents) != 1 && len(local.Parents) != 2) {
				return errors.Join(errors.New("pending publication captured second-parent chain is invalid"), localErr)
			}
			localID = local.Parents[len(local.Parents)-1]
		}
	}
	base, err := _budgetedRemoteCommit(ctx, r.options, value.BaseCommit, r.budget)
	if err != nil || base.AuthorUserID != r.binding.UserID || base.Root != value.BaseRoot {
		return errors.Join(errors.New("pending publication Base is invalid"), err)
	}
	baseLinked, err := _remoteCommitDescendsFrom(ctx, r.options, value.BaseCommit, r.binding.SyncBase, r.binding.UserID, r.budget)
	if err != nil || !baseLinked {
		return errors.Join(errors.New("pending publication Base is not anchored to the binding Sync Base"), err)
	}
	previousRemote := r.binding.SyncBase
	if sequence[0].id == value.CapturedCommit {
		previousRemote = value.BaseCommit
	}
	for index, entry := range sequence {
		remoteID := entry.commit.Parents[0]
		remote, remoteErr := _budgetedRemoteCommit(ctx, r.options, remoteID, r.budget)
		if remoteErr != nil || remote.AuthorUserID != r.binding.UserID {
			return errors.Join(fmt.Errorf("pending publication merge Remote %d is invalid", index), remoteErr)
		}
		linked, linkErr := _remoteCommitDescendsFrom(ctx, r.options, remoteID, previousRemote, r.binding.UserID, r.budget)
		if linkErr != nil || !linked {
			return errors.Join(fmt.Errorf("pending publication merge Remote %d is not anchored to its predecessor", index), linkErr)
		}
		if remoteID == value.BaseCommit && remote.Root != value.BaseRoot {
			return errors.New("pending publication Base root does not match merge history")
		}
		previousRemote = remoteID
	}
	return nil
}

func (r _syncPublicationRound) upload(ctx context.Context, snapshot worktreeSnapshot, pending _syncPublicationState) (_publicationOutcome, error) {
	if pending.LegacyRevalidationRequired {
		return _publicationOutcome{}, errors.New("legacy pending publication requires deletion revalidation before publication")
	}
	var directories []scannedObject
	if pending.CandidateCommit != pending.CapturedCommit {
		rebuilt, err := _rebuildPendingMerge(ctx, r.options, r.binding, snapshot, pending, r.budget)
		if err != nil {
			return _publicationOutcome{}, fmt.Errorf("rebuild pending recursive merge for upload: %w", err)
		}
		if err := checkSelectedConflictTargets(r.options.scanConfig.ignore, rebuilt.promotions); err != nil {
			return _publicationOutcome{}, errors.Join(err, discardPendingPublication(ctx, r.db, r.binding.Worktree, pending))
		}
		directories = rebuilt.directories
	}
	return r.uploadPrepared(ctx, snapshot, pending, directories)
}

func (r _syncPublicationRound) uploadPrepared(ctx context.Context, snapshot worktreeSnapshot, pending _syncPublicationState,
	directories []scannedObject) (_publicationOutcome, error) {
	var baseline scanFileCache
	if pending.ExpectedHead == r.binding.SyncBase && pending.CandidateCommit == pending.CapturedCommit {
		baseline = r.options.scanConfig.verifiedFiles
	}
	if err := uploadSnapshotChanges(ctx, r.options, snapshot, baseline); err != nil {
		return _publicationOutcome{}, err
	}
	if err := uploadMissingSyncCommit(ctx, r.options, pending.CapturedCommit, pending.CapturedData); err != nil {
		return _publicationOutcome{}, err
	}
	if err := uploadMergedDirectories(ctx, r.options, directories); err != nil {
		return _publicationOutcome{}, err
	}
	if err := uploadCandidateHistory(ctx, r.options, pending.CandidateHistory); err != nil {
		return _publicationOutcome{}, err
	}
	if pending.CandidateCommit != pending.CapturedCommit {
		if err := uploadMissingSyncCommit(ctx, r.options, pending.CandidateCommit, pending.CandidateData); err != nil {
			return _publicationOutcome{}, err
		}
	}
	return r.publish(ctx, snapshot, pending)
}

func (r _syncPublicationRound) publish(ctx context.Context, snapshot worktreeSnapshot, pending _syncPublicationState) (_publicationOutcome, error) {
	current, err := headBeforePublication(ctx, r.options, r.config, pending._publicationCandidate, r.binding.SyncBaseRoot)
	if err != nil {
		return _publicationOutcome{}, err
	}
	if *current.CommitID != pending.ExpectedHead {
		return r.resume(ctx, snapshot, current, pending)
	}
	if current.ETag != pending.ExpectedETag {
		if err := refreshPendingETag(ctx, r.db, r.binding.Worktree, &pending, current.ETag); err != nil {
			return _publicationOutcome{}, err
		}
	}
	if err := verifyIgnoredPublication(ctx, r.options, r.binding.UserID, *current.CommitID, pending.CandidateRoot); err != nil {
		if errors.Is(err, errSyncIgnoreBlocked) {
			err = errors.Join(err, discardPendingPublication(ctx, r.db, r.binding.Worktree, pending))
		}
		return _publicationOutcome{}, err
	}
	if err := _assertPendingPublication(ctx, r.db, r.binding.Worktree, pending); err != nil {
		return _publicationOutcome{}, err
	}
	_, _, publishErr := updateRemoteHead(ctx, r.options.base, r.binding.LibraryID, r.options.token, pending.ExpectedETag, pending.CandidateCommit)
	published, observed, err := headAfterPublication(ctx, r.options, publishErr, r.binding.SyncBaseRoot)
	if err != nil {
		return _publicationOutcome{}, err
	}
	if published.CommitID == nil {
		return _publicationOutcome{}, errors.Join(publishErr, errors.New("library Head became empty during publication"))
	}
	switch *published.CommitID {
	case pending.CandidateCommit:
		return r.resume(ctx, observed, published, pending)
	case pending.ExpectedHead:
		if published.ETag != pending.ExpectedETag {
			if err := refreshPendingETag(ctx, r.db, r.binding.Worktree, &pending, published.ETag); err != nil {
				return _publicationOutcome{}, errors.Join(publishErr, err)
			}
		}
		return _publicationOutcome{kind: _publicationOutcomeRerunSync}, errors.Join(publishErr, errors.New("library Head publication did not complete; rerun sync"))
	default:
		outcome, err := r.resume(ctx, observed, published, pending)
		if err != nil {
			return outcome, errors.Join(publishErr, err)
		}
		return outcome, nil
	}
}

func uploadMissingSyncCommit(ctx context.Context, options bindOptions, id string, data []byte) error {
	missing, err := checkRemoteObjects(ctx, options, []clientObjectReference{{ObjectID: id, ObjectType: "Commit"}})
	if err != nil || !missing["commits\x00"+id] {
		return err
	}
	return putMetadata(ctx, options.base, options.libraryID, options.token, "commits", id, data)
}

func uploadMergedDirectories(ctx context.Context, options bindOptions, values []scannedObject) error {
	byID := make(map[string]scannedObject, len(values))
	for _, value := range values {
		byID[value.id] = value
	}
	ids := make([]string, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	references := make([]clientObjectReference, 0, len(ids))
	for _, id := range ids {
		references = append(references, clientObjectReference{ObjectID: id, ObjectType: "Directory"})
	}
	missing, err := checkRemoteObjects(ctx, options, references)
	if err != nil {
		return err
	}
	for _, id := range ids {
		value := byID[id]
		if missing["directories\x00"+id] {
			if err := putMetadata(ctx, options.base, options.libraryID, options.token, "directories", id, value.data); err != nil {
				return err
			}
		}
	}
	return nil
}

func uploadCandidateHistory(ctx context.Context, options bindOptions, history [][]byte) error {
	if len(history) == 0 {
		return nil
	}
	references := make([]clientObjectReference, 0, len(history))
	for _, data := range history {
		references = append(references, clientObjectReference{ObjectID: object.ID(data), ObjectType: "Commit"})
	}
	missing, err := checkRemoteObjects(ctx, options, references)
	if err != nil {
		return err
	}
	for _, data := range history {
		id := object.ID(data)
		if missing["commits\x00"+id] {
			if err := putMetadata(ctx, options.base, options.libraryID, options.token, "commits", id, data); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r _syncPublicationRound) finalize(ctx context.Context, snapshot worktreeSnapshot, etag string, pending _syncPublicationState) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := updateBindingAndIndex(ctx, tx, r.binding, pending.CandidateCommit, pending.CandidateRoot, etag, snapshot.indexPaths()); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	if err := _deletePendingPublication(ctx, tx, r.binding.Worktree, pending,
		"publication changed during finalization"); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("finalize publication: %w", err)
	}
	return nil
}
