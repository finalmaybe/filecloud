package clientapp

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mingming-cn/filecloud/internal/syncignore"
)

func TestMergeDeletionReviewsOnlyParticipatingUnpublishedRemovals(t *testing.T) {
	_, a, at, b, bt, _ := newTrackedSyncPair(t, 12)
	selection := filepath.Join(t.TempDir(), "scope.json")
	writeLibraryIgnoreFile(t, selection, `{"Default":false,"Paths":{"tracked-000":true,"tracked-001":true,"tracked-002":true}}`)
	t.Setenv(syncignore.SelectionEnv, selection)
	if err := syncTestWorktree(t, b, bt); err != nil {
		t.Fatal(err)
	}
	t.Setenv(syncignore.SelectionEnv, "")
	if err := os.Remove(filepath.Join(at, "tracked-000")); err != nil {
		t.Fatal(err)
	}
	if err := syncTestWorktreeConfirmingDeletes(t, a, at); err != nil {
		t.Fatal(err)
	}
	t.Setenv(syncignore.SelectionEnv, selection)
	if err := os.Remove(filepath.Join(bt, "tracked-001")); err != nil {
		t.Fatal(err)
	}
	var required *deleteConfirmationRequiredError
	if err := syncTestWorktree(t, b, bt); !errors.As(err, &required) || required.deleted != 1 || required.tracked != 2 {
		t.Fatalf("expected confirmation for one of two remaining selected paths: %v", err)
	}
	page := testDeletionPage(t, b, bt, required.candidate[:deleteCandidatePrefixLen], 0)
	if len(page.Paths) != 1 || page.Paths[0] != "tracked-001" {
		t.Fatalf("wrong deletion list: %q", page.Paths)
	}
	if err := confirmTestDeletion(t, b, bt, required.candidate[:deleteCandidatePrefixLen], libraryClientConfig{}); err != nil {
		t.Fatal(err)
	}
}

func TestConflictReplayStopsAtCapturedParent(t *testing.T) {
	env, a, at, b, bt, _, _ := newSyncPair(t)
	ctx := t.Context()
	binding := readTestBinding(t, a, at)
	lib, err := env.store.GetLibrary(ctx, testClientUserID, testClientLibraryID)
	if err != nil {
		t.Fatal(err)
	}
	for range maxSyncParentWalk + 1 {
		data, id, err := canonicalCommit(testClientUserID, testClientDeviceID, binding.SyncBaseRoot, []string{*lib.HeadCommitID}, time.Now)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = env.store.PutObject(ctx, testClientUserID, testClientLibraryID, "commits", id, bytes.NewReader(data)); err != nil {
			t.Fatal(err)
		}
		lib, err = env.store.UpdateLibraryHead(ctx, testClientUserID, testClientLibraryID, lib.HeadCommitID, lib.HeadVersion, id, nil, time.Now())
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range [][2]string{{a, at}, {b, bt}} {
		if err := syncTestWorktree(t, v[0], v[1]); err != nil {
			t.Fatal(err)
		}
	}
	writeLibraryIgnoreFile(t, filepath.Join(at, "base"), "remote")
	if err := syncTestWorktree(t, a, at); err != nil {
		t.Fatal(err)
	}
	writeLibraryIgnoreFile(t, filepath.Join(bt, "base"), "local")
	if err := syncTestWorktree(t, b, bt); err != nil {
		t.Fatal(err)
	}
	assertTestConverged(t, env, b, bt)
}

func TestIndependentStateDirectoriesClaimAndReleaseWorktree(t *testing.T) {
	env := newImportedBinding(t)
	other, _ := newClientPaths(t)
	args := bindArgs(other, env.environment.server.URL, testClientLibraryID, env.worktree, testOtherDeviceID)
	run := func(extra ...string) error {
		return runTest(t.Context(), append(args, extra...), strings.NewReader(env.environment.token), io.Discard, io.Discard)
	}
	var out bytes.Buffer
	if err := runTest(t.Context(), append(args, "--preview-merge"), strings.NewReader(env.environment.token), &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	var preview folderMergePreview
	if err := json.Unmarshal(out.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	candidate := preview.Candidate
	if err := run("--merge-existing", candidate); !errors.Is(err, errWorktreeOverlap) {
		t.Fatalf("second state directory claimed the same tree: %v", err)
	}
	if err := runTest(t.Context(), []string{"library", "unbind", "--client-dir", env.clientDir, "--worktree", env.worktree}, nil, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := run("--merge-existing", candidate); err != nil {
		t.Fatal(err)
	}
}
