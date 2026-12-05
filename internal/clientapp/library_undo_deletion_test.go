package clientapp

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUndoDeletionDoesNotReplaceOccupiedPath(t *testing.T) {
	s := newImportedBinding(t)
	path := filepath.Join(s.worktree, "local")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	var required *deleteConfirmationRequiredError
	if err := syncTestWorktree(t, s.clientDir, s.worktree); !errors.As(err, &required) {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	args := []string{"library", "undo-deletion", "--client-dir", s.clientDir, "--worktree", s.worktree, "--candidate", required.candidate[:12]}
	if err := runTest(t.Context(), args, nil, io.Discard, io.Discard); !errors.Is(err, errUndoOccupied) {
		t.Fatalf("occupied directory: %v", err)
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		t.Fatal("local directory was replaced")
	}
	if countClientRows(t, s.clientDir, "sync_deletion_undos", s.worktree) != 0 || readTestSyncPublication(t, s.clientDir, s.worktree).DeleteConfirmed {
		t.Fatal("failed preflight changed the candidate")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := runTest(t.Context(), args, nil, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "data" {
		t.Fatalf("restored file: %q, %v", got, err)
	}
	if err := syncTestWorktree(t, s.clientDir, s.worktree); err != nil {
		t.Fatal(err)
	}
	if got := readTestBinding(t, s.clientDir, s.worktree); got.SyncBase != s.binding.SyncBase {
		t.Fatal("unmodified restored file generated a new publication")
	}
}

func TestUndoDeletionRestoresParentTimeWithoutPublishing(t *testing.T) {
	s := newImportedBinding(t)
	parent := filepath.Join(s.worktree, "folder")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(parent, "note")
	if err := os.WriteFile(file, []byte("note"), 0600); err != nil {
		t.Fatal(err)
	}
	stamp := time.Unix(1600000000, 0)
	if err := os.Chtimes(parent, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if err := syncTestWorktree(t, s.clientDir, s.worktree); err != nil {
		t.Fatal(err)
	}
	head := restoreTestHead(t, s)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	var pending *deleteConfirmationRequiredError
	if err := syncTestWorktree(t, s.clientDir, s.worktree); !errors.As(err, &pending) {
		t.Fatal(err)
	}
	args := []string{"library", "undo-deletion", "--client-dir", s.clientDir, "--worktree", s.worktree, "--candidate", pending.candidate[:12]}
	if err := runTest(t.Context(), args, nil, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := syncTestWorktree(t, s.clientDir, s.worktree); err != nil {
		t.Fatal(err)
	}
	if restoreTestHead(t, s) != head {
		t.Fatal("undo changed the snapshot of the containing directory")
	}
}

func TestUndoDeletionRecoversOnlyReviewedPathsAndResumes(t *testing.T) {
	env, aDir, aTree, bDir, bTree, puts := newTrackedSyncPair(t, 51)
	write := func(root, path, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, path), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(path, content string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(bTree, path))
		if err != nil || string(data) != content {
			t.Fatalf("%s: got %q, %v", path, data, err)
		}
	}
	if err := os.MkdirAll(filepath.Join(aTree, "项目", "空目录"), 0700); err != nil {
		t.Fatal(err)
	}
	write(aTree, "项目/file.txt", "old version")
	write(aTree, "untouched", "unrelated")
	if err := syncTestWorktree(t, aDir, aTree); err != nil {
		t.Fatal(err)
	}
	if err := syncTestWorktree(t, bDir, bTree); err != nil {
		t.Fatal(err)
	}
	matches, _ := filepath.Glob(filepath.Join(bTree, "tracked-*"))
	for _, path := range matches {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.RemoveAll(filepath.Join(bTree, "项目")); err != nil {
		t.Fatal(err)
	}
	var required *deleteConfirmationRequiredError
	if err := syncTestWorktree(t, bDir, bTree); !errors.As(err, &required) {
		t.Fatalf("expected pending deletion, got %v", err)
	}
	prefix := required.candidate[:12]
	undo := func(prefix string, config libraryClientConfig) error {
		config.checkFilesystem = func(*os.File) error { return nil }
		return runUndoDeletion(t.Context(), []string{"--client-dir", bDir, "--worktree", bTree, "--candidate", prefix}, io.Discard, io.Discard, config)
	}
	if err := undo(strings.Repeat("0", 12), libraryClientConfig{}); !errors.Is(err, _errWrongDeletePrefix) {
		t.Fatalf("stale review: %v", err)
	}
	write(bTree, "tracked-000", "new local edits")
	if err := os.Remove(filepath.Join(bTree, "untouched")); err != nil {
		t.Fatal(err)
	}
	write(aTree, "项目/file.txt", "new cloud version")
	if err := syncTestWorktree(t, aDir, aTree); err != nil {
		t.Fatal(err)
	}
	before := readTestBinding(t, bDir, bTree)
	puts.Store(0)
	stop := errors.New("interrupted after atomic installation")
	if err := undo(prefix, libraryClientConfig{afterCheckoutInstall: func(string, string) error { return stop }}); !errors.Is(err, stop) {
		t.Fatalf("interrupt recovery: %v", err)
	}
	st, err := readLibraryStatus(t.Context(), bDir, canonicalTestWorktree(t, bTree), "", 0)
	if err != nil || st.Deletion == nil || !st.Deletion.UndoStarted || st.NextCommand[2] != "undo-deletion" {
		t.Fatalf("recovery status: %+v %v", st, err)
	}
	if err := confirmTestDeletion(t, bDir, bTree, prefix, libraryClientConfig{}); !errors.Is(err, errUndoInProgress) {
		t.Fatalf("confirmed during local recovery: %v", err)
	}
	if err := syncTestWorktree(t, bDir, bTree); !errors.Is(err, errUndoInProgress) {
		t.Fatalf("synchronized during local recovery: %v", err)
	}
	write(aTree, "项目/file.txt", "newer after interruption")
	if err := syncTestWorktree(t, aDir, aTree); err != nil {
		t.Fatal(err)
	}
	head := restoreTestHead(t, importedBinding{environment: env})
	if err := undo(prefix, libraryClientConfig{}); err != nil {
		t.Fatal(err)
	}
	if puts.Load() != 0 || readTestBinding(t, bDir, bTree) != before || restoreTestHead(t, importedBinding{environment: env}) != head {
		t.Fatal("local recovery published or advanced Sync Base")
	}
	check("tracked-000", "new local edits")
	check("tracked-050", "base")
	check("项目/file.txt", "new cloud version")
	if entries, err := os.ReadDir(filepath.Join(bTree, "项目", "空目录")); err != nil || len(entries) != 0 {
		t.Fatalf("empty directory: %v %v", entries, err)
	}
	if _, err := os.Stat(filepath.Join(bTree, "untouched")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unreviewed path touched: %v", err)
	}
	for _, table := range []string{"pending_publications", "sync_deletion_undos", "sync_deletion_pages", "checkout_paths", "fs_actions"} {
		if countClientRows(t, bDir, table, bTree) != 0 {
			t.Fatalf("leftover %s", table)
		}
	}
	if err := undo(prefix, libraryClientConfig{}); !errors.Is(err, _errWrongDeletePrefix) {
		t.Fatalf("reused finished candidate: %v", err)
	}
}
