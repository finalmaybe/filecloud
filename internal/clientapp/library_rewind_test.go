package clientapp

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	libraryapi "github.com/mingming-cn/filecloud/internal/library"
)

func TestSyncRejectsRestoredServerMissingPublishedBase(t *testing.T) {
	current := newLibraryCLIEnvironment(t, libraryapi.Config{})
	backup := newLibraryCLIEnvironment(t, libraryapi.Config{})
	// Both stores start with the same owner, credentials and initial commit.
	start := func(env libraryCLIEnvironment) (string, string) {
		dir, tree := newClientPaths(t)
		args := bindArgs(dir, env.server.URL, testClientLibraryID, tree, testClientDeviceID)
		err := runLibraryWithConfig(t.Context(), args[1:], strings.NewReader(env.token+"\n"), io.Discard, io.Discard, libraryClientConfig{
			checkFilesystem: func(*os.File) error { return nil },
			now:             func() time.Time { return time.Unix(1750000000, 0) },
		})
		if err != nil {
			t.Fatal(err)
		}
		return dir, tree
	}
	a, first := start(current)
	old, archived := start(backup)
	if readTestBinding(t, a, first).SyncBase != readTestBinding(t, old, archived).SyncBase {
		t.Fatal("backup did not start at the same commit")
	}
	var restored atomic.Bool
	var writes atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if restored.Load() {
			if r.Method == http.MethodPut {
				writes.Add(1)
			}
			backup.handler.ServeHTTP(w, r)
			return
		}
		current.handler.ServeHTTP(w, r)
	}))
	defer proxy.Close()
	bindPeer := func() (string, string) {
		t.Helper()
		dir, tree := newClientPaths(t)
		args := bindArgs(dir, proxy.URL, testClientLibraryID, tree, testOtherDeviceID)
		if err := runTest(t.Context(), args, strings.NewReader(current.token+"\n"), io.Discard, io.Discard); err != nil {
			t.Fatal(err)
		}
		return dir, tree
	}
	receiver, empty := bindPeer()
	writeLibraryIgnoreFile(t, filepath.Join(first, "new"), "newer than backup")
	if err := syncTestWorktree(t, a, first); err != nil {
		t.Fatal(err)
	}
	// A fully downloaded target may be present in the local cache even when
	// the restored server still recognizes only this receiver's old base.
	interrupted := errors.New("stop before registering filesystem actions")
	err := runLibraryWithConfig(t.Context(), []string{"sync", "--client-dir", receiver, "--worktree", empty}, nil, io.Discard, io.Discard, libraryClientConfig{
		checkFilesystem:           func(*os.File) error { return nil },
		beforeSyncRecoveryPrepare: func() error { return interrupted },
	})
	if !errors.Is(err, interrupted) {
		t.Fatal(err)
	}
	dir, tree := bindPeer()
	before := readTestBinding(t, dir, tree)
	restored.Store(true)
	if err := syncTestWorktree(t, receiver, empty); !errors.Is(err, errSyncBaseUnavailable) {
		t.Fatalf("resumed checkout against restored server: %v", err)
	}
	if _, err := os.Stat(filepath.Join(empty, "new")); !errors.Is(err, os.ErrNotExist) || readPendingCheckoutTarget(t, receiver, empty) != before.SyncBase {
		t.Fatal("checkout applied or lost its fixed target after rollback")
	}
	check := func() {
		t.Helper()
		if err := syncTestWorktree(t, dir, tree); err == nil || syncErrorCode(err) != "sync_base_unavailable" {
			t.Fatalf("sync against restored server: %v", err)
		}
		checkLibraryIgnoreFile(t, filepath.Join(tree, "new"), "newer than backup")
		if writes.Load() != 0 || readTestBinding(t, dir, tree) != before || countClientRows(t, dir, "pending_checkouts", tree) != 0 || countClientRows(t, dir, "pending_publications", tree) != 0 {
			t.Fatal("restored server changed the binding, work queue or server")
		}
	}
	check()
	// The restored copy may have already accepted another edit at the same Head version.
	writeLibraryIgnoreFile(t, filepath.Join(archived, "branch"), "other history")
	if err := syncTestWorktree(t, old, archived); err != nil {
		t.Fatal(err)
	}
	writeLibraryIgnoreFile(t, filepath.Join(tree, "draft"), "offline")
	check()
	restored.Store(false)
	if err := syncTestWorktree(t, receiver, empty); err != nil {
		t.Fatal(err)
	}
	assertTestConverged(t, current, receiver, empty)
	if err := syncTestWorktree(t, dir, tree); err != nil {
		t.Fatal(err)
	}
	assertTestConverged(t, current, dir, tree)

	// An approval granted on the original history must not replan a deletion
	// against the restored copy or discard the original pending candidate.
	if err := os.Remove(filepath.Join(tree, "draft")); err != nil {
		t.Fatal(err)
	}
	var confirmation *deleteConfirmationRequiredError
	if err := syncTestWorktree(t, dir, tree); !errors.As(err, &confirmation) {
		t.Fatalf("creating pending deletion: %v", err)
	}
	before = readTestBinding(t, dir, tree)
	approve := func() error {
		return confirmTestDeletion(t, dir, tree, confirmation.candidate[:deleteCandidatePrefixLen], libraryClientConfig{})
	}
	restored.Store(true)
	if err := approve(); !errors.Is(err, errSyncBaseUnavailable) {
		t.Fatalf("pending deletion after rollback: %v", err)
	}
	if writes.Load() != 0 || readTestBinding(t, dir, tree) != before || countClientRows(t, dir, "pending_publications", tree) != 1 {
		t.Fatal("restored server changed the pending deletion")
	}
	restored.Store(false)
	if err := approve(); err != nil {
		t.Fatal(err)
	}
	assertTestConverged(t, current, dir, tree)
}
