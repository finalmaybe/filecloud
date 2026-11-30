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

	"github.com/mingming-cn/filecloud/internal/object"
	"github.com/mingming-cn/filecloud/internal/syncignore"
)

func setLibrarySelection(t *testing.T, text string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "selection.json")
	writeLibraryIgnoreFile(t, file, text)
	t.Setenv(syncignore.SelectionEnv, file)
	return file
}

func checkSelectionAbsent(t *testing.T, tree, path string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(tree, filepath.FromSlash(path))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("excluded path %q: expected absence, got %v", path, err)
	}
}

func TestLibrarySelectionCheckAndInitialBind(t *testing.T) {
	t.Setenv(syncignore.Env, "")
	t.Setenv(syncignore.SelectionEnv, "")
	env, publisherDir, publisherTree, _, _ := newEmptySyncPair(t)
	remote := map[string]string{
		"folder/deep/chosen.txt": "picked", "folder/deep/other.txt": "excluded sibling",
		"folder/other/other.txt": "excluded directory", "archive/old.txt": "excluded archive",
		"folder/team/a.txt": "whole selected directory", "folder/team/skip.tmp": "global ignore",
	}
	for path, value := range remote {
		writeLibraryIgnoreFile(t, filepath.Join(publisherTree, filepath.FromSlash(path)), value)
	}
	if err := syncTestWorktree(t, publisherDir, publisherTree); err != nil {
		t.Fatal(err)
	}
	var gets atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/blocks/") {
			gets.Add(1)
		}
		env.handler.ServeHTTP(w, r)
	}))
	t.Cleanup(proxy.Close)
	clientDir, tree := newClientPaths(t)
	writeLibraryIgnoreFile(t, filepath.Join(tree, "folder", "deep", "existing.txt"), "excluded local")
	setLibraryIgnoreRules(t, `{"Patterns":["*.tmp"],"Selection":{"Default":true}}`)
	setLibrarySelection(t, `{"Default":false,"Paths":{"folder/deep/chosen.txt":true,"folder/team":true,"archive/future.txt":true}}`)
	check := func(wantEmpty bool, wantItems int) {
		t.Helper()
		var out bytes.Buffer
		if err := runTest(t.Context(), []string{"library", "check-directory", "--worktree", tree}, nil, &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		var result struct {
			Empty      bool
			LocalItems int
		}
		if err := json.Unmarshal(out.Bytes(), &result); err != nil || result.Empty != wantEmpty || result.LocalItems != wantItems {
			t.Fatalf("check-directory = %s, %v; want Empty=%t LocalItems=%d", out.String(), err, wantEmpty, wantItems)
		}
	}
	check(true, 0)
	chosen := filepath.Join(tree, "folder", "deep", "chosen.txt")
	writeLibraryIgnoreFile(t, chosen, "local selected item")
	check(false, 1)
	if err := os.Remove(chosen); err != nil {
		t.Fatal(err)
	}
	if err := runTest(t.Context(), bindArgs(clientDir, proxy.URL, testClientLibraryID, tree, testOtherDeviceID),
		strings.NewReader(env.token+"\n"), io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got := gets.Load(); got != 2 {
		t.Fatalf("initial bind downloaded %d blocks, want 2 selected blocks", got)
	}
	checkLibraryIgnoreFile(t, chosen, "picked")
	checkLibraryIgnoreFile(t, filepath.Join(tree, "folder", "team", "a.txt"), "whole selected directory")
	checkLibraryIgnoreFile(t, filepath.Join(tree, "folder", "deep", "existing.txt"), "excluded local")
	for _, path := range []string{"archive", "folder/deep/other.txt", "folder/other", "folder/team/skip.tmp"} {
		checkSelectionAbsent(t, tree, path)
	}
	before := mustAcceptanceHead(t, env)
	if err := syncTestWorktree(t, clientDir, tree); err != nil {
		t.Fatal(err)
	}
	if got := mustAcceptanceHead(t, env); got != before {
		t.Fatalf("projection changed Head: %s → %s", before, got)
	}
}

func TestLibrarySelectionPreservesRemoteAcrossMissingAndDeletedParent(t *testing.T) {
	t.Setenv(syncignore.Env, "")
	t.Setenv(syncignore.SelectionEnv, "")
	env, publisherDir, publisherTree, _, _ := newEmptySyncPair(t)
	sync := func(dir, tree string) {
		t.Helper()
		if err := syncTestWorktree(t, dir, tree); err != nil {
			t.Fatal(err)
		}
	}
	writeLibraryIgnoreFile(t, filepath.Join(publisherTree, "folder", "other", "initial.txt"), "initial remote excluded")
	sync(publisherDir, publisherTree)
	const newExcluded = "new remote excluded content"
	excludedBlock := object.ID([]byte(newExcluded))
	var excludedGets atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/blocks/"+excludedBlock) {
			excludedGets.Add(1)
		}
		env.handler.ServeHTTP(w, r)
	}))
	t.Cleanup(proxy.Close)
	dir, tree := newClientPaths(t)
	selection := setLibrarySelection(t, `{"Paths":{"folder/deep/chosen.txt":true,"publish.txt":true}}`)
	if err := runTest(t.Context(), bindArgs(dir, proxy.URL, testClientLibraryID, tree, testOtherDeviceID),
		strings.NewReader(env.token+"\n"), io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	checkSelectionAbsent(t, tree, "folder")
	t.Setenv(syncignore.SelectionEnv, "")
	writeLibraryIgnoreFile(t, filepath.Join(publisherTree, "folder", "deep", "new.txt"), newExcluded)
	sync(publisherDir, publisherTree)

	t.Setenv(syncignore.SelectionEnv, selection)
	writeLibraryIgnoreFile(t, filepath.Join(tree, "publish.txt"), "selected local")
	writeLibraryIgnoreFile(t, filepath.Join(tree, "never-upload.txt"), "unselected local")
	sync(dir, tree) // Merge an unrelated local change without reifying the missing parent.
	checkSelectionAbsent(t, tree, "folder")
	if got := excludedGets.Load(); got != 0 {
		t.Fatalf("requested an unselected block %d times", got)
	}
	t.Setenv(syncignore.SelectionEnv, "")
	sync(publisherDir, publisherTree)
	checkLibraryIgnoreFile(t, filepath.Join(publisherTree, "publish.txt"), "selected local")
	checkSelectionAbsent(t, publisherTree, "never-upload.txt")
	writeLibraryIgnoreFile(t, filepath.Join(publisherTree, "folder", "deep", "chosen.txt"), "selected remote")
	sync(publisherDir, publisherTree)

	t.Setenv(syncignore.SelectionEnv, selection)
	sync(dir, tree)
	checkLibraryIgnoreFile(t, filepath.Join(tree, "folder", "deep", "chosen.txt"), "selected remote")
	checkSelectionAbsent(t, tree, "folder/deep/new.txt")
	if err := os.RemoveAll(filepath.Join(tree, "folder")); err != nil {
		t.Fatal(err)
	}
	if err := syncTestWorktreeConfirmingDeletes(t, dir, tree); err != nil {
		t.Fatal(err)
	}
	checkSelectionAbsent(t, tree, "folder")
	if got := excludedGets.Load(); got != 0 {
		t.Fatalf("requested an unselected block %d times", got)
	}
	t.Setenv(syncignore.SelectionEnv, "")
	if err := syncTestWorktreeConfirmingDeletes(t, publisherDir, publisherTree); err != nil {
		t.Fatal(err)
	}
	checkSelectionAbsent(t, publisherTree, "folder/deep/chosen.txt")
	checkLibraryIgnoreFile(t, filepath.Join(publisherTree, "folder", "deep", "new.txt"), newExcluded)
	checkLibraryIgnoreFile(t, filepath.Join(publisherTree, "folder", "other", "initial.txt"), "initial remote excluded")
}

func TestLibrarySelectionPinsCheckoutAndRejoins(t *testing.T) {
	t.Setenv(syncignore.Env, "")
	t.Setenv(syncignore.SelectionEnv, "")
	env, publisherDir, publisherTree, _, _ := newEmptySyncPair(t)
	writeLibraryIgnoreFile(t, filepath.Join(publisherTree, "folder", "first.txt"), "first from remote")
	writeLibraryIgnoreFile(t, filepath.Join(publisherTree, "folder", "second.txt"), "second from remote")
	if err := syncTestWorktree(t, publisherDir, publisherTree); err != nil {
		t.Fatal(err)
	}
	head := mustAcceptanceHead(t, env)
	file := setLibrarySelection(t, `{"Paths":{"folder/first.txt":true}}`)
	dir, tree := newClientPaths(t)
	args := bindArgs(dir, env.server.URL, testClientLibraryID, tree, testOtherDeviceID)
	interrupted := errors.New("interrupt selective bind before materializing")
	if err := runLibraryWithConfig(t.Context(), args[1:], strings.NewReader(env.token+"\n"), io.Discard, io.Discard, libraryClientConfig{
		checkFilesystem: func(*os.File) error { return nil }, beforeCheckoutMaterialize: func() error { return interrupted },
	}); !errors.Is(err, interrupted) {
		t.Fatalf("selective bind interruption: %v", err)
	}
	writeLibraryIgnoreFile(t, file, `{"Paths":{"folder/second.txt":true}}`)
	if err := runTest(t.Context(), args, strings.NewReader(env.token+"\n"), io.Discard, io.Discard); err != nil {
		t.Fatalf("resume with pinned selection: %v", err)
	}
	first := filepath.Join(tree, "folder", "first.txt")
	checkLibraryIgnoreFile(t, first, "first from remote")
	checkSelectionAbsent(t, tree, "folder/second.txt")
	writeLibraryIgnoreFile(t, first, "first changed locally while excluded")
	if err := syncTestWorktree(t, dir, tree); err != nil {
		t.Fatal(err)
	}
	checkLibraryIgnoreFile(t, first, "first changed locally while excluded")
	checkLibraryIgnoreFile(t, filepath.Join(tree, "folder", "second.txt"), "second from remote")
	if got := mustAcceptanceHead(t, env); got != head {
		t.Fatalf("reselecting changed Head: %s → %s", head, got)
	}
}

func TestLibrarySelectionPreservesConflictUntilCopyTargetIsSelected(t *testing.T) {
	t.Setenv(syncignore.Env, "")
	t.Setenv(syncignore.SelectionEnv, "")
	env, localDir, localTree, remoteDir, remoteTree, _, _ := newSyncPair(t)
	sync := func(dir, tree string) {
		t.Helper()
		if err := syncTestWorktree(t, dir, tree); err != nil {
			t.Fatal(err)
		}
	}
	localFile := filepath.Join(localTree, "folder", "report.txt")
	remoteFile := filepath.Join(remoteTree, "folder", "report.txt")
	writeLibraryIgnoreFile(t, localFile, "common base")
	sync(localDir, localTree)
	sync(remoteDir, remoteTree)
	writeLibraryIgnoreFile(t, remoteFile, "remote edit")
	sync(remoteDir, remoteTree)
	head := mustAcceptanceHead(t, env)
	file := setLibrarySelection(t, `{"Paths":{"folder/report.txt":true}}`)
	writeLibraryIgnoreFile(t, localFile, "local edit")
	if err := syncTestWorktree(t, localDir, localTree); !errors.Is(err, errCheckoutIgnoreRulesChanged) || syncErrorCode(err) != "ignore_rules_changed" {
		t.Fatalf("conflict with excluded destination: %v", err)
	}
	if got := mustAcceptanceHead(t, env); got != head {
		t.Fatalf("excluded conflict copy changed Head: %s → %s", head, got)
	}
	checkLibraryIgnoreFile(t, localFile, "local edit")
	checkLibraryIgnoreFile(t, remoteFile, "remote edit")
	writeLibraryIgnoreFile(t, file, `{"Paths":{"folder":true}}`)
	sync(localDir, localTree)
	checkLibraryIgnoreFile(t, localFile, "remote edit")
	copies, err := filepath.Glob(filepath.Join(localTree, "folder", "report (Filecloud conflict *).txt"))
	if err != nil || len(copies) != 1 {
		t.Fatalf("conflict copies = %v, %v", copies, err)
	}
	checkLibraryIgnoreFile(t, copies[0], "local edit")
}

func TestLibrarySelectionBlocksUnselectedFileAtTraversalPrefix(t *testing.T) {
	t.Setenv(syncignore.Env, "")
	t.Setenv(syncignore.SelectionEnv, "")
	env, localDir, localTree, remoteDir, remoteTree, _, _ := newSyncPair(t)
	writeLibraryIgnoreFile(t, filepath.Join(remoteTree, "folder", "report.txt"), "remote file")
	if err := syncTestWorktree(t, remoteDir, remoteTree); err != nil {
		t.Fatal(err)
	}
	if err := syncTestWorktree(t, localDir, localTree); err != nil {
		t.Fatal(err)
	}
	head := mustAcceptanceHead(t, env)
	setLibrarySelection(t, `{"Paths":{"folder/report.txt":true}}`)
	folder := filepath.Join(localTree, "folder")
	if err := os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}
	writeLibraryIgnoreFile(t, folder, "unselected local file")
	if err := syncTestWorktree(t, localDir, localTree); !errors.Is(err, errSyncIgnoreBlocked) {
		t.Fatalf("blocked traversal prefix: %v", err)
	}
	checkLibraryIgnoreFile(t, folder, "unselected local file")
	checkLibraryIgnoreFile(t, filepath.Join(remoteTree, "folder", "report.txt"), "remote file")
	if got := mustAcceptanceHead(t, env); got != head {
		t.Fatalf("blocked traversal prefix changed Head: %s → %s", head, got)
	}
}
