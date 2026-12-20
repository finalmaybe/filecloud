package clientapp

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mingming-cn/filecloud/internal/syncignore"
)

func TestLibrarySyncFileActivityTracksAppliedAndPublishedChanges(t *testing.T) {
	t.Setenv(syncignore.Env, "")
	_, publisherDir, publisherTree, subscriberDir, subscriberTree, _, _ := newSyncPair(t)
	const rel = "资料/计划.txt"
	file := filepath.Join(publisherTree, filepath.FromSlash(rel))
	if err := os.Mkdir(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	writeLibraryIgnoreFile(t, file, "new")
	stop := func() error { return errors.New("injected interruption") }
	assertSyncFileActivity(t, publisherDir, publisherTree, libraryClientConfig{beforeHeadCAS: stop}, "failed", nil)
	assertSyncFileActivity(t, publisherDir, publisherTree, libraryClientConfig{}, "ok", []syncFileChange{{"upload", "added", rel}})
	assertSyncFileActivity(t, subscriberDir, subscriberTree, libraryClientConfig{}, "ok", []syncFileChange{{"download", "added", rel}})

	writeLibraryIgnoreFile(t, file, "new content")
	assertSyncFileActivity(t, publisherDir, publisherTree, libraryClientConfig{}, "ok", []syncFileChange{{"upload", "updated", rel}})
	assertSyncFileActivity(t, subscriberDir, subscriberTree, libraryClientConfig{beforeFinalize: stop}, "failed", nil)
	assertSyncFileActivity(t, subscriberDir, subscriberTree, libraryClientConfig{}, "ok", []syncFileChange{{"download", "updated", rel}})

	if err := os.RemoveAll(filepath.Dir(file)); err != nil {
		t.Fatal(err)
	}
	assertSyncFileActivity(t, publisherDir, publisherTree, libraryClientConfig{}, "needs_confirmation", nil)
	pending := readTestSyncPublication(t, publisherDir, publisherTree)
	assertSyncFileActivity(t, publisherDir, publisherTree, libraryClientConfig{}, "ok", []syncFileChange{{"upload", "deleted", rel}}, "--confirm-delete", pending.CandidateCommit[:deleteCandidatePrefixLen])
	assertSyncFileActivity(t, subscriberDir, subscriberTree, libraryClientConfig{}, "ok", []syncFileChange{{"download", "deleted", rel}})
	assertSyncFileActivity(t, subscriberDir, subscriberTree, libraryClientConfig{}, "no_change", nil)

	if err := os.Mkdir(filepath.Join(publisherTree, "empty"), 0700); err != nil {
		t.Fatal(err)
	}
	assertSyncFileActivity(t, publisherDir, publisherTree, libraryClientConfig{}, "ok", nil)
	assertSyncFileActivity(t, subscriberDir, subscriberTree, libraryClientConfig{}, "ok", nil)
}

func TestLibrarySyncFileActivityUsesMergeFirstParentAndCheckoutView(t *testing.T) {
	t.Setenv(syncignore.Env, "")
	for _, test := range []struct {
		name          string
		remoteInLocal bool
		want          []syncFileChange
	}{
		{"different files", false, []syncFileChange{{"upload", "added", "local.txt"}, {"download", "added", "remote.txt"}}},
		{"remote changes already in local tree", true, []syncFileChange{{"upload", "added", "local.txt"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, publisherDir, publisherTree, subscriberDir, subscriberTree, _, _ := newSyncPair(t)
			write := func(tree, name string) {
				path := filepath.Join(tree, name)
				writeLibraryIgnoreFile(t, path, name)
				stamp := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
				if err := os.Chtimes(path, stamp, stamp); err != nil {
					t.Fatal(err)
				}
			}
			write(publisherTree, "remote.txt")
			if err := syncTestWorktree(t, publisherDir, publisherTree); err != nil {
				t.Fatal(err)
			}
			if test.remoteInLocal {
				write(subscriberTree, "remote.txt")
			}
			write(subscriberTree, "local.txt")
			assertSyncFileActivity(t, subscriberDir, subscriberTree, libraryClientConfig{}, "ok", test.want)
		})
	}
}

func TestLibrarySyncFileActivityOmitsIgnoredFilesUntilTheyAreApplied(t *testing.T) {
	t.Setenv(syncignore.Env, "")
	_, publisherDir, publisherTree, subscriberDir, subscriberTree, _, _ := newSyncPair(t)
	const rel = "notes.tmp"
	writeLibraryIgnoreFile(t, filepath.Join(publisherTree, rel), "remote")
	if err := syncTestWorktree(t, publisherDir, publisherTree); err != nil {
		t.Fatal(err)
	}
	setLibraryIgnoreRules(t, `{"Patterns":["*.tmp"]}`)
	assertSyncFileActivity(t, subscriberDir, subscriberTree, libraryClientConfig{}, "ok", nil)
	if _, err := os.Stat(filepath.Join(subscriberTree, rel)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ignored remote file was applied: %v", err)
	}
	t.Setenv(syncignore.Env, "")
	assertSyncFileActivity(t, subscriberDir, subscriberTree, libraryClientConfig{}, "ok", []syncFileChange{{"download", "added", rel}})
}

func TestLibrarySyncFileActivityNeedsExplicitJSONLOptIn(t *testing.T) {
	t.Setenv(syncignore.Env, "")
	state := newImportedBinding(t)
	const file = "not-in-default-output.txt"
	writeLibraryIgnoreFile(t, filepath.Join(state.worktree, file), "round one")
	out, err := runSyncFileActivityTest(t, state.clientDir, state.worktree, libraryClientConfig{}, "--output=jsonl")
	if err != nil || out != "{\"type\":\"scan_completed\"}\n{\"type\":\"result\",\"outcome\":\"ok\"}\n" {
		t.Fatalf("ordinary JSONL output changed: %q, %v", out, err)
	}
	writeLibraryIgnoreFile(t, filepath.Join(state.worktree, file), "round two")
	out, err = runSyncFileActivityTest(t, state.clientDir, state.worktree, libraryClientConfig{}, "--file-changes")
	if err != nil || out != "library synchronized\n" {
		t.Fatalf("text output changed: %q, %v", out, err)
	}
}

func TestSyncProgressCountsTransferredFiles(t *testing.T) {
	t.Setenv(syncignore.Env, "")
	_, publisherDir, publisherTree, subscriberDir, subscriberTree, _, _ := newSyncPair(t)
	const name, data = "进度.txt", "progress content"
	writeLibraryIgnoreFile(t, filepath.Join(publisherTree, name), data)
	for _, tc := range []struct{ dir, tree, stage string }{{publisherDir, publisherTree, "upload"}, {subscriberDir, subscriberTree, "download"}} {
		out, err := runSyncFileActivityTest(t, tc.dir, tc.tree, libraryClientConfig{}, "--output=jsonl", "--progress")
		if err != nil {
			t.Fatal(err)
		}
		var finished bool
		dec := json.NewDecoder(strings.NewReader(out))
		for dec.More() {
			var p syncProgress
			if err := dec.Decode(&p); err != nil {
				t.Fatal(err)
			}
			if p.Type == "progress" && p.Stage == tc.stage && p.Completed == 1 && p.Total == 1 && p.Path == name && p.Bytes == int64(len(data)) && p.Transferred == p.Bytes {
				finished = true
			}
		}
		if !finished || strings.Contains(out, tc.tree) {
			t.Fatalf("missing or unsafe progress: %s", out)
		}
	}
}

func TestSyncProgressCompletesDuplicateDownloads(t *testing.T) {
	t.Setenv(syncignore.Env, "")
	_, aDir, a, bDir, b, _, _ := newSyncPair(t)
	const data = "same block"
	for _, name := range []string{"one", "two"} {
		writeLibraryIgnoreFile(t, filepath.Join(a, name), data)
	}
	if err := syncTestWorktree(t, aDir, a); err != nil {
		t.Fatal(err)
	}
	out, err := runSyncFileActivityTest(t, bDir, b, libraryClientConfig{}, "--output=jsonl", "--progress")
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(strings.NewReader(out))
	var last syncProgress
	for dec.More() {
		var p syncProgress
		if err := dec.Decode(&p); err != nil {
			t.Fatal(err)
		}
		if p.Stage == "download" {
			last = p
		}
	}
	size := int64(len(data))
	if last.Completed != 2 || last.Total != 2 || last.Bytes != 2*size || last.Transferred != size || last.Path != "two" {
		t.Fatalf("expected two files with one transfer, got %+v", last)
	}
}

func TestSyncRecoveryAfterLibraryDeletionDuringPublish(t *testing.T) {
	t.Setenv(syncignore.Env, "")
	env, aDir, a, bDir, b, _, _ := newSyncPair(t)
	ctx := t.Context()
	lib, err := env.store.GetLibrary(ctx, testClientUserID, testClientLibraryID)
	if err != nil {
		t.Fatal(err)
	}
	writeLibraryIgnoreFile(t, filepath.Join(a, "from-A"), "A")
	writeLibraryIgnoreFile(t, filepath.Join(b, "from-B"), "B")
	// Delete after A has uploaded its candidate, before the Head CAS. B is offline.
	config := libraryClientConfig{beforeHeadCAS: func() error {
		return env.store.TrashLibrary(ctx, lib.OwnerUserID, lib.ID, lib.Name, lib.HeadVersion, time.Now())
	}}
	for _, device := range []struct{ dir, tree string }{{aDir, a}, {bDir, b}} {
		out, err := runSyncFileActivityTest(t, device.dir, device.tree, config, "--output=jsonl", "--progress")
		if err == nil || !strings.Contains(out, "library_unavailable") {
			t.Fatalf("expected a stopped sync, got %v: %s", err, out)
		}
		config.beforeHeadCAS = nil
	}
	if err := env.store.RestoreLibrary(ctx, lib.OwnerUserID, lib.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	restored, err := env.store.GetLibrary(ctx, lib.OwnerUserID, lib.ID)
	if err != nil || restored.HeadCommitID == nil || *restored.HeadCommitID != *lib.HeadCommitID {
		t.Fatalf("restoration changed the published version: %v", err)
	}
	for _, device := range []struct{ dir, tree string }{{bDir, b}, {aDir, a}, {bDir, b}, {aDir, a}} {
		if err := syncTestWorktree(t, device.dir, device.tree); err != nil {
			t.Fatal(err)
		}
	}
	for _, tree := range []string{a, b} {
		for name, want := range map[string]string{"base": "base", "from-A": "A", "from-B": "B"} {
			got, err := os.ReadFile(filepath.Join(tree, name))
			if err != nil || string(got) != want {
				t.Fatalf("%s did not converge: %q, %v", name, got, err)
			}
		}
	}
}

func TestSyncStreamBoundsFileActivity(t *testing.T) {
	var out bytes.Buffer
	stream := syncStream{writer: &out}
	for range 3 {
		stream.recordFileChanges(make([]syncFileChange, maxSyncFileChanges))
	}
	if err := stream.finish(nil); err != nil || bytes.Count(out.Bytes(), []byte(`"type":"file_changed"`)) != maxSyncFileChanges {
		t.Fatalf("unbounded file activity: %d records, %v", bytes.Count(out.Bytes(), []byte(`"type":"file_changed"`)), err)
	}
}

func assertSyncFileActivity(t *testing.T, clientDir, tree string, config libraryClientConfig, outcome string, want []syncFileChange, extra ...string) {
	t.Helper()
	out, err := runSyncFileActivityTest(t, clientDir, tree, config, append([]string{"--output=jsonl", "--file-changes"}, extra...)...)
	if (err != nil) != (outcome == "failed" || outcome == "needs_confirmation") {
		t.Fatalf("sync error = %v, want outcome %s; output: %s", err, outcome, out)
	}
	var got []syncFileChange
	var result string
	dec := json.NewDecoder(strings.NewReader(out))
	for {
		var msg struct {
			Type, Outcome string
			syncFileChange
		}
		if err := dec.Decode(&msg); err == io.EOF {
			break
		} else if err != nil || result != "" {
			t.Fatalf("invalid JSONL stream: %s (%v)", out, err)
		}
		switch msg.Type {
		case "file_changed":
			got = append(got, msg.syncFileChange)
		case "result":
			result = msg.Outcome
		}
	}
	if result != outcome || !slices.Equal(got, want) {
		t.Fatalf("outcome, changes = %q, %+v; want %q, %+v; output: %s", result, got, outcome, want, out)
	}
}

func runSyncFileActivityTest(t *testing.T, clientDir, tree string, config libraryClientConfig, flags ...string) (string, error) {
	t.Helper()
	config.checkFilesystem = func(*os.File) error { return nil }
	var out bytes.Buffer
	err := runLibraryWithConfig(t.Context(), append([]string{"sync", "--client-dir", clientDir, "--worktree", tree}, flags...),
		strings.NewReader(""), &out, io.Discard, config)
	return out.String(), err
}
