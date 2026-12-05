package clientapp

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mingming-cn/filecloud/internal/library"
	"github.com/mingming-cn/filecloud/internal/object"
)

func TestExistingFolderMergeWithoutEmptyAncestor(t *testing.T) {
	e := newLibraryCLIEnvironment(t, library.Config{})
	base := mustServerURL(t, e.server.URL)
	ctx := t.Context()
	token := []byte(e.token)
	put := func(kind string, data []byte) string {
		t.Helper()
		id := object.ID(data)
		if err := putMetadata(ctx, base, testClientLibraryID, token, kind, id, data); err != nil {
			t.Fatal(err)
		}
		return id
	}
	emptyFile := put("files", object.File{}.Bytes())
	const stamp = "2025-01-01T00:00:00Z"
	root := put("directories", object.Directory{Entries: []object.DirectoryEntry{{Name: "remote", Type: "File", ID: emptyFile, ModifiedAt: stamp}, {Name: "shared", Type: "File", ID: emptyFile, ModifiedAt: stamp}}}.Bytes())
	head := put("commits", object.Commit{Root: root, AuthorUserID: testClientUserID, DeviceID: testOtherDeviceID, CreatedAt: stamp, Message: "WebDAV PUT"}.Bytes())
	if _, _, err := updateRemoteHead(ctx, base, testClientLibraryID, token, `"head-version-0"`, head); err != nil {
		t.Fatal(err)
	}
	dir, tree := newClientPaths(t)
	writeLibraryIgnoreFile(t, filepath.Join(tree, "local"), "new")
	writeLibraryIgnoreFile(t, filepath.Join(tree, "shared"), "local edit")
	args := bindArgs(dir, e.server.URL, testClientLibraryID, tree, testClientDeviceID)
	var out bytes.Buffer
	run := func(extra ...string) {
		t.Helper()
		out.Reset()
		if err := runTest(ctx, append(args, extra...), strings.NewReader(e.token), &out, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	run("--preview-merge")
	var plan folderMergePreview
	if err := json.Unmarshal(out.Bytes(), &plan); err != nil || plan.Conflict.Count != 1 || plan.Upload.Count != 1 || plan.Download.Count != 1 {
		t.Fatalf("preview %+v: %v", plan, err)
	}
	run("--merge-existing", plan.Candidate)
	interrupted := errors.New("stop before publication")
	err := runLibraryWithConfig(ctx, []string{"sync", "--client-dir", dir, "--worktree", tree}, nil, io.Discard, io.Discard, libraryClientConfig{checkFilesystem: func(*os.File) error { return nil }, beforeHeadCAS: func() error { return interrupted }})
	if !errors.Is(err, interrupted) {
		t.Fatalf("expected interrupted publication, got %v", err)
	}
	// Another device can advance Head while this local import is interrupted.
	nextRoot := put("directories", object.Directory{Entries: []object.DirectoryEntry{{Name: "later", Type: "File", ID: emptyFile, ModifiedAt: stamp}, {Name: "remote", Type: "File", ID: emptyFile, ModifiedAt: stamp}, {Name: "shared", Type: "File", ID: emptyFile, ModifiedAt: stamp}}}.Bytes())
	next := put("commits", object.Commit{Root: nextRoot, Parents: []string{head}, AuthorUserID: testClientUserID, DeviceID: testOtherDeviceID, CreatedAt: stamp, Message: "WebDAV PUT"}.Bytes())
	if _, _, err := updateRemoteHead(ctx, base, testClientLibraryID, token, `"head-version-1"`, next); err != nil {
		t.Fatal(err)
	}
	if err := syncTestWorktree(t, dir, tree); err != nil {
		t.Fatal(err)
	}
	checkLibraryIgnoreFile(t, filepath.Join(tree, "remote"), "")
	checkLibraryIgnoreFile(t, filepath.Join(tree, "shared"), "")
	checkLibraryIgnoreFile(t, filepath.Join(tree, "local"), "new")
	entries, err := os.ReadDir(tree)
	if err != nil || len(entries) != 5 {
		t.Fatalf("merged entries %v: %v", entries, err)
	}
	for _, entry := range entries {
		if entry.Name() != "local" && entry.Name() != "shared" && entry.Name() != "remote" && entry.Name() != "later" {
			checkLibraryIgnoreFile(t, filepath.Join(tree, entry.Name()), "local edit")
		}
	}
	assertTestConverged(t, e, dir, tree)
}

func TestExistingFolderPreviewRejectsChangedHeadAndCaseCollision(t *testing.T) {
	state := newImportedBinding(t)
	var transfers atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut || strings.Contains(r.URL.Path, "/blocks/") {
			transfers.Add(1)
		}
		state.environment.handler.ServeHTTP(w, r)
	}))
	defer proxy.Close()
	dir, tree := newClientPaths(t)
	local := filepath.Join(tree, "LOCAL")
	if err := os.WriteFile(local, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	args := bindArgs(dir, proxy.URL, testClientLibraryID, tree, testOtherDeviceID)
	var out bytes.Buffer
	run := func(extra ...string) error {
		out.Reset()
		return runTest(t.Context(), append(args, extra...), strings.NewReader(state.environment.token+"\n"), &out, io.Discard)
	}
	if err := run("--preview-merge"); !errors.Is(err, errMergeNameCollision) {
		t.Fatalf("case collision not reported: %v", err)
	}
	if err := os.Rename(local, filepath.Join(tree, "other")); err != nil {
		t.Fatal(err)
	}
	if err := run("--preview-merge"); err != nil {
		t.Fatal(err)
	}
	var plan folderMergePreview
	if err := json.Unmarshal(out.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if plan.Upload.Count != 1 || plan.Download.Count != 1 || plan.Conflict.Count != 0 {
		t.Fatalf("unexpected preview: %+v", plan)
	}
	if err := os.WriteFile(filepath.Join(state.worktree, "local"), []byte("new remote content"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := runTest(t.Context(), []string{"library", "sync", "--client-dir", state.clientDir, "--worktree", state.worktree}, nil, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	var stale staleSyncCandidate
	if err := run("--merge-existing", plan.Candidate); !errors.As(err, &stale) {
		t.Fatalf("stale confirmation: %v", err)
	}
	if transfers.Load() != 0 {
		t.Fatalf("preview or stale confirmation transferred file data or published a version")
	}
	if _, err := os.Stat(filepath.Join(dir, _clientDatabaseName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected binding database: %v", err)
	}
}
