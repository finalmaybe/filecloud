package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mingming-cn/filecloud/internal/object"
	"github.com/mingming-cn/filecloud/internal/syncignore"
	"github.com/zalando/go-keyring"
)

// Set both paths to exercise the bundled CLI and a real, disposable server on the host filesystem.
func TestDesktopTwoDevices(t *testing.T) {
	cli, server := os.Getenv("FILECLOUD_DESKTOP_CLI"), os.Getenv("FILECLOUD_DESKTOP_SERVER")
	if cli == "" || server == "" {
		t.Skip("set FILECLOUD_DESKTOP_CLI and FILECLOUD_DESKTOP_SERVER")
	}
	keyring.MockInit()
	root, err := os.MkdirTemp(".", ".desktop-acceptance-")
	must(t, err)
	defer os.RemoveAll(root)
	root, err = filepath.Abs(root)
	must(t, err)
	data := filepath.Join(root, "data")
	pass := newUUID()[:18]
	run := func(stdin string, args ...string) {
		c := exec.Command(server, args...)
		c.Stdin = strings.NewReader(stdin)
		must(t, c.Run())
	}
	run("", "init", "--data-dir", data)
	run(pass, "user", "add", "--data-dir", data, "--username", "desktop-test", "--password-stdin")
	defaults := Policy{TrashDays: 47, HistoryDays: 121}
	process := exec.Command(server, "serve", "--data-dir", data, "--listen", "127.0.0.1:0",
		"--trash-days", fmt.Sprint(defaults.TrashDays), "--history-days", fmt.Sprint(defaults.HistoryDays))
	out, err := process.StdoutPipe()
	must(t, err)
	must(t, process.Start())
	defer func() { _ = process.Process.Kill(); _ = process.Wait() }()
	line, err := bufio.NewReader(out).ReadString('\n')
	must(t, err)
	addr, ok := strings.CutPrefix(strings.TrimSpace(line), "listening on ")
	if !ok {
		t.Fatal("no server address")
	}
	var build struct{ Version, Commit string }
	raw, err := exec.Command(cli, "version").Output()
	must(t, err)
	must(t, json.Unmarshal(raw, &build))
	if _, err := newWorkspace(filepath.Join(root, "mismatch"), cli, "wrong", build.Commit); err == nil {
		t.Fatal("accepted mismatched companion")
	}
	makeDevice := func(n string) *Workspace {
		s, err := newWorkspace(filepath.Join(root, n), cli, build.Version, build.Commit)
		must(t, err)
		must(t, s.CheckServer("http://"+addr))
		needsCode, err := s.StartLogin("http://"+addr, "desktop-test", pass, n)
		must(t, err)
		if needsCode {
			t.Fatal("a password-only account requested a second step")
		}
		return s
	}
	a := makeDevice("a")
	must(t, a.CreateLibrary("资料库", 0, 0))
	b := makeDevice("b")
	if len(b.Snapshot().Libraries) != 1 {
		t.Fatal("missing remote library")
	}
	id := b.Snapshot().Libraries[0].ID
	bind := func(s *Workspace, name string) string {
		path := filepath.Join(root, name)
		must(t, os.Mkdir(path, 0700))
		s.pick = func() (string, error) { return path, nil }
		p, err := s.PickDirectory(id)
		must(t, err)
		probe := filepath.Join(path, "check.txt")
		must(t, os.WriteFile(probe, []byte("existing"), 0600))
		check, err := s.CheckDirectory(id)
		must(t, err)
		if check.Empty || check.LocalItems != 1 || check.Published != (s == b) {
			t.Fatal("directory import/download branch did not match actual state")
		}
		must(t, os.Remove(probe))
		check, err = s.CheckDirectory(id)
		must(t, err)
		if check.Path != path || !check.Empty || check.Filesystem == "" {
			t.Fatal("incorrect directory preflight")
		}
		must(t, s.Bind(id, p, false))
		return p
	}
	pa := bind(a, "work a")
	pb := bind(b, "work b")
	t.Run("recover status probe", func(t *testing.T) {
		cli := a.cli
		a.cli = filepath.Join(root, "unavailable-companion")
		_, err := a.readStatus(a.bound[id])
		a.cli = cli
		if err == nil || a.autoSyncEnabled(id) {
			t.Fatal("cannot start sync with unreadable status")
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		defer a.stopWatches()
		a.tick(ctx, time.Now().Add(time.Minute))
		if !a.autoSyncEnabled(id) || a.watches[id] == nil {
			t.Fatal("binding did not resume after status became readable")
		}
	})
	fileActivityCount := func(s *Workspace, direction, change, path string) int {
		count := 0
		for _, activity := range s.Snapshot().Activity {
			if activity.LibraryID == id && activity.Kind == "file_changed" && activity.Direction == direction && activity.Change == change && activity.Path == path {
				count++
			}
		}
		return count
	}
	for i := range 10 {
		must(t, os.WriteFile(filepath.Join(pa, fmt.Sprint(i)), []byte("sync data"), 0600))
	}
	t.Run("event-driven sync", func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		var workers sync.WaitGroup
		defer func() { stop(); workers.Wait() }()
		for _, device := range []*Workspace{a, b} {
			workers.Go(func() { device.runAutoSync(ctx) })
		}
		waitFile := func(device *Workspace, dir, name, want string) {
			t.Helper()
			deadline := time.Now().Add(10 * time.Second) // shorter than one fallback round
			for time.Now().Before(deadline) {
				device.mu.Lock()
				buf, err := os.ReadFile(filepath.Join(dir, name))
				device.mu.Unlock()
				if err == nil && string(buf) == want {
					return
				}
				time.Sleep(50 * time.Millisecond)
			}
			t.Fatalf("%s did not arrive before the fallback poll", name)
		}
		waitFile(b, pb, "0", "sync data")
		if fileActivityCount(a, "upload", "added", "0") != 1 || fileActivityCount(b, "download", "added", "0") != 1 {
			t.Fatal("automatic sync did not record the created file on both devices")
		}
		// The startup sync has completed on both ends. Neither edit calls sync manually.
		saved := time.Now()
		must(t, os.WriteFile(filepath.Join(pb, "0"), []byte("edited on B"), 0600))
		waitFile(a, pa, "0", "edited on B")
		if fileActivityCount(b, "upload", "updated", "0") != 1 || fileActivityCount(a, "download", "updated", "0") != 1 {
			t.Fatal("automatic sync did not record the changed file on both devices")
		}
		t.Logf("local edit to second device: %s", time.Since(saved).Round(time.Millisecond))
		must(t, a.SetPaused(id, true))
		must(t, os.WriteFile(filepath.Join(pa, "0"), []byte("sync data"), 0600))
		last := a.Snapshot().Libraries[0].LastSuccess
		a.tick(ctx, time.Now().Add(fallbackSyncInterval))
		if a.Snapshot().Libraries[0].LastSuccess != last {
			t.Fatal("paused binding ran a sync")
		}
		must(t, a.SetPaused(id, false))
		waitFile(b, pb, "0", "sync data")
	})
	t.Run("undo local deletion from the review", func(t *testing.T) {
		must(t, os.Remove(filepath.Join(pa, "0")))
		if err := a.RequestSync(id); err == nil || err.Error() != "delete_confirmation" {
			t.Fatalf("protected deletion: %v", err)
		}
		v, err := a.ReviewDeletion(id)
		must(t, err)
		must(t, a.query(nil, a.token, "logout", "--server", a.active.Server, "--token-stdin"))
		_, err = a.StartLogin("http://"+addr, "desktop-test", pass, "a")
		must(t, err)
		if a.autoSyncEnabled(id) || a.Snapshot().Libraries[0].Pending != "delete-confirmation" {
			t.Fatal("re-login bypassed deletion confirmation")
		}
		reviewed, err := a.ReviewDeletion(id)
		must(t, err)
		if reviewed.Candidate != v.Candidate {
			t.Fatal("re-login changed the deletion candidate")
		}
		must(t, a.UndoDeletion(*reviewed))
		for _, dir := range []string{pa, pb} {
			data, err := os.ReadFile(filepath.Join(dir, "0"))
			must(t, err)
			if string(data) != "sync data" {
				t.Fatalf("unexpected restored bytes %q", data)
			}
		}
		if a.Snapshot().Libraries[0].Pending != "none" || a.ConfirmDeletion(*v) == nil {
			t.Fatal("restored candidate still actionable")
		}
	})
	must(t, os.Remove(filepath.Join(pa, "0")))
	if err := a.RequestSync(id); err == nil {
		t.Fatal("protected deletion not stopped")
	}
	if fileActivityCount(a, "upload", "deleted", "0") != 0 {
		t.Fatal("unconfirmed deletion recorded as published")
	}
	review, err := a.ReviewDeletion(id)
	must(t, err)
	if review.Deleted != 1 || review.Tracked != 10 {
		t.Fatal("incorrect deletion impact")
	}
	if err := a.Unbind(id); err == nil {
		t.Fatal("unbound a protected deletion")
	}
	t.Run("recheck deletion after changing ignore rules without approval", func(t *testing.T) {
		must(t, a.SetIgnoreRules(syncignore.Rules{Patterns: []string{"0"}}))
		if err := a.RequestSync(id); err == nil || err.Error() != "stale_candidate" {
			t.Fatalf("rechecking old deletion: %v", err)
		}
		if a.Snapshot().Libraries[0].Pending == "delete-confirmation" {
			t.Fatal("stale deletion still needs approval")
		}
		must(t, a.SetIgnoreRules(syncignore.Rules{}))
		if err := a.RequestSync(id); err == nil || err.Error() != "delete_confirmation" {
			t.Fatalf("rechecking an actual deletion: %v", err)
		}
	})
	review, err = a.ReviewDeletion(id)
	must(t, err)
	must(t, b.RequestSync(id))
	_, err = os.Stat(filepath.Join(pb, "0"))
	must(t, err)
	wrong := *review
	wrong.Candidate = "000000000000"
	if err := a.ConfirmDeletion(wrong); err == nil {
		t.Fatal("stale confirmation accepted")
	}
	a, err = newWorkspace(filepath.Join(root, "a"), cli, build.Version, build.Commit)
	must(t, err)
	if a.Snapshot().Libraries[0].Pending != "delete-confirmation" || fileActivityCount(a, "upload", "added", "0") != 1 {
		t.Fatal("lost pending state or file activity on reopen")
	}
	t.Run("retention defaults after restart", func(t *testing.T) {
		before := a.Snapshot()
		if before.DefaultTrashDays != 0 || before.DefaultHistoryDays != 0 || before.CatalogFresh {
			t.Fatal("expected a not-yet-refreshed catalog after restart")
		}
		got, err := a.RetentionDefaults()
		must(t, err)
		if got != defaults {
			t.Fatalf("server defaults = %+v, want %+v", got, defaults)
		}
		if a.Snapshot() != before {
			t.Fatal("reading defaults changed the workspace view")
		}
	})
	review, err = a.ReviewDeletion(id)
	must(t, err)
	page, err := a.DeletionPaths(*review, 0)
	must(t, err)
	if !slices.Equal(page.Paths, []string{"0"}) || page.NextOffset != 0 {
		t.Fatalf("deletion paths after restart: %+v", page)
	}
	a.CancelReview()
	if _, err := a.DeletionPaths(*review, 0); !errors.Is(err, commandError("stale_candidate")) {
		t.Fatalf("cancelled review returned paths: %v", err)
	}
	if a.ConfirmDeletion(*review) == nil {
		t.Fatal("cancelled review could be submitted")
	}
	review, err = a.ReviewDeletion(id)
	must(t, err)
	must(t, os.WriteFile(filepath.Join(pa, "1"), []byte("changed after review"), 0600))
	if err := a.ConfirmDeletion(*review); err == nil || err.Error() != "stale_candidate" {
		t.Fatalf("changed worktree: %v", err)
	}
	if a.RequestSync(id) == nil {
		t.Fatal("new candidate did not require confirmation")
	}
	next, err := a.ReviewDeletion(id)
	must(t, err)
	if next.Candidate == review.Candidate {
		t.Fatal("changed candidate reused its approval")
	}
	must(t, a.ConfirmDeletion(*next))
	must(t, b.RequestSync(id))
	if _, err := os.Stat(filepath.Join(pb, "0")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("confirmed deletion not received")
	}
	must(t, a.RequestSync(id))
	must(t, b.RequestSync(id))
	if fileActivityCount(a, "upload", "deleted", "0") != 1 || fileActivityCount(b, "download", "deleted", "0") != 1 {
		t.Fatal("confirmed deletion not recorded exactly once")
	}
	totals, err := a.LibraryStats(id)
	must(t, err)
	if !totals.Published || totals.Items != "9" {
		t.Fatalf("incorrect published item count: %s", totals.Items)
	}
	h, err := a.History(id, "")
	must(t, err)
	if len(h.Commits) < 2 {
		t.Fatal("missing mainline history")
	}
	// A historical preview must never authorize a different candidate, including after cancellation.
	old := h.Commits[1].CommitId
	files, err := a.Files(id, old, ".", 0, "-name")
	must(t, err)
	if files.CommitId != old || len(files.Entries) != 10 {
		t.Fatal("snapshot selection drifted")
	}
	if files.Entries[0].Name != "9" || files.Entries[9].Name != "0" {
		t.Fatal("desktop file list did not use the requested name order")
	}
	preview, err := a.PreviewFile(id, old, "0")
	must(t, err)
	if preview.Media != "text/plain" || preview.Content != "sync data" {
		t.Fatal("preview does not match selected snapshot")
	}
	impact, err := a.PreviewRestore(id, old, "0")
	must(t, err)
	if impact == nil || impact.Created != 1 || impact.SourcePath != "0" {
		t.Fatal("missing restore impact")
	}
	must(t, a.FinishRestore(*impact, false))
	if a.FinishRestore(*impact, true) == nil {
		t.Fatal("cancelled restore was accepted")
	}
	impact, err = a.PreviewRestore(id, old, "0")
	must(t, err)
	must(t, os.WriteFile(filepath.Join(pa, "1"), []byte("edit during preview"), 0600))
	if err := a.FinishRestore(*impact, true); !errors.Is(err, commandError("stale_candidate")) {
		t.Fatalf("changed restore: %v", err)
	}
	must(t, a.RequestSync(id))
	impact, err = a.PreviewRestore(id, old, "0")
	must(t, err)
	must(t, a.FinishRestore(*impact, true))
	must(t, b.RequestSync(id))
	if raw, err := os.ReadFile(filepath.Join(pb, "0")); err != nil || string(raw) != "sync data" {
		t.Fatal("restored file did not converge")
	}
	bin, err := a.Trash(id, 0)
	must(t, err)
	if len(bin.Entries) == 0 {
		t.Fatal("missing deleted file")
	}
	entry := bin.Entries[0]
	for target, want := range map[string]bool{"0": false, "0/child": false, "new/child": true} {
		got, err := a.CheckRestoreLocation(id, target)
		must(t, err)
		if got != want {
			t.Fatal("incorrect restore preflight")
		}
	}
	if err := a.RestoreTrash(id, entry.ID, "0"); err == nil {
		t.Fatal("trash restore replaced existing file")
	}
	must(t, a.RestoreTrash(id, entry.ID, "renamed"))
	free, err := a.CheckRestoreLocation(id, "RENAMED")
	must(t, err)
	if free {
		t.Fatal("case-folded collision was marked available")
	}
	policy := Policy{TrashDays: 30, HistoryDays: 1}
	change, err := a.Retention(id, policy, false, "")
	must(t, err)
	if change.Token == "" {
		t.Fatal("shortened retention without preview")
	}
	if _, err := a.Retention(id, policy, true, "wrong"); err == nil {
		t.Fatal("accepted stale retention approval")
	}
	_, err = a.Retention(id, policy, true, change.Token)
	must(t, err)
	// Compare only real, journal-reported conflict copies; a comparison never edits the worktree.
	must(t, a.RequestSync(id))
	must(t, b.RequestSync(id))
	must(t, os.WriteFile(filepath.Join(pa, "1"), []byte("remote text"), 0600))
	must(t, os.WriteFile(filepath.Join(pb, "1"), []byte("local text"), 0600))
	must(t, a.RequestSync(id))
	must(t, b.RequestSync(id))
	copies := b.Snapshot().Libraries[0].Conflicts
	if len(copies) != 1 {
		t.Fatalf("expected one preserved conflict, got %d", len(copies))
	}
	for side, want := range map[bool]string{false: "remote text", true: "local text"} {
		v, err := b.ConflictPreview(id, copies[0], side)
		must(t, err)
		if v.Content != want {
			t.Fatal("incorrect conflict side")
		}
	}
	must(t, b.DismissConflict(id, copies[0]))
	if _, err := os.Stat(filepath.Join(pb, filepath.FromSlash(copies[0].Target))); err != nil {
		t.Fatal("dismissing a comparison removed its file")
	}
	info, err := b.LibraryInfo(id)
	must(t, err)
	versions, err := b.FileVersions(id, info.HeadCommitId, "1", "")
	must(t, err)
	if len(versions.Versions) < 2 {
		t.Fatal("missing historical file version")
	}
	past := versions.Versions[len(versions.Versions)-1]
	newHead, err := b.RestoreVersion(id, past.CommitId, "1", info.HeadCommitId)
	must(t, err)
	if newHead == info.HeadCommitId {
		t.Fatal("file restore did not publish")
	}
	if _, err := b.RestoreVersion(id, past.CommitId, "1", info.HeadCommitId); err == nil {
		t.Fatal("accepted stale file-version anchor")
	}
	// Removing a connection keeps the folder. Reusing an identical folder must not publish a version.
	must(t, a.RequestSync(id))
	a.pick = func() (string, error) { return pa, nil }
	checkOriginal := func() *FolderMerge {
		t.Helper()
		p, err := a.PickDirectory(id)
		must(t, err)
		if p != pa {
			t.Fatal("selected another directory")
		}
		check, err := a.CheckDirectory(id)
		must(t, err)
		if check.Merge == nil {
			t.Fatal("no existing folder preview")
		}
		return check.Merge
	}
	must(t, a.Unbind(id))
	if !checkOriginal().Identical {
		t.Fatal("unchanged folder did not match")
	}
	if err := a.Bind(id, pa, false); err == nil {
		t.Fatal("merged without consent")
	}
	must(t, a.Bind(id, pa, true))
	unchanged, err := a.LibraryInfo(id)
	must(t, err)
	if unchanged.HeadCommitId != newHead {
		t.Fatal("unchanged folder published a version")
	}
	must(t, a.Unbind(id))
	untouched := filepath.Join(pb, "2")
	beforeRestore, err := os.Stat(untouched)
	must(t, err)
	must(t, b.RequestSync(id))
	afterRestore, err := os.Stat(untouched)
	must(t, err)
	if !os.SameFile(beforeRestore, afterRestore) || !beforeRestore.ModTime().Equal(afterRestore.ModTime()) {
		t.Fatal("restoring file 1 replaced or retimed the unrelated file 2")
	}
	originalRemote, err := os.ReadFile(filepath.Join(pb, "1"))
	must(t, err)
	must(t, os.WriteFile(filepath.Join(pb, "remote-only"), []byte("from remote"), 0600))
	must(t, b.RequestSync(id))
	must(t, os.WriteFile(filepath.Join(pa, "1"), []byte("from local"), 0600))
	must(t, os.WriteFile(filepath.Join(pa, "local-only"), []byte("new"), 0600))
	if merge := checkOriginal(); merge.Upload.Count != 1 || merge.Download.Count != 1 || merge.Conflict.Count != 1 {
		t.Fatalf("unexpected merge impact: %+v", merge)
	}
	must(t, os.WriteFile(filepath.Join(pa, "local-only"), []byte("revised"), 0600))
	if err := a.Bind(id, pa, true); !errors.Is(err, commandError("stale_candidate")) {
		t.Fatalf("accepted or misreported changed folder: %v", err)
	}
	if a.bound[id].Phase != "" {
		t.Fatal("stale preview established a binding")
	}
	checkOriginal()
	must(t, a.Bind(id, pa, true))
	must(t, b.RequestSync(id))
	pairs := a.Snapshot().Libraries[0].Conflicts
	if len(pairs) != 1 || pairs[0].Source != "1" {
		t.Fatalf("missing merge conflict: %+v", pairs)
	}
	for _, dir := range []string{pa, pb} {
		for name, want := range map[string]string{"1": string(originalRemote), "local-only": "revised", "remote-only": "from remote", pairs[0].Target: "from local"} {
			got, err := os.ReadFile(filepath.Join(dir, name))
			must(t, err)
			if string(got) != want {
				t.Fatalf("wrong merged content at %s", name)
			}
		}
	}
	t.Run("device-wide sync ignore rules", func(t *testing.T) {
		write := func(dir, name, text string) {
			t.Helper()
			must(t, os.WriteFile(filepath.Join(dir, name), []byte(text), 0600))
		}
		check := func(dir, name, want string) {
			t.Helper()
			got, err := os.ReadFile(filepath.Join(dir, name))
			must(t, err)
			if string(got) != want {
				t.Fatalf("%s = %q, want %q", name, got, want)
			}
		}
		write(pb, "draft.tmp", "original")
		must(t, b.RequestSync(id))
		must(t, a.RequestSync(id))
		check(pa, "draft.tmp", "original")

		must(t, a.SetIgnoreRules(syncignore.Rules{SkipHidden: true, Patterns: []string{"*.tmp"}}))
		a, err = newWorkspace(a.root, cli, build.Version, build.Commit)
		must(t, err)
		write(pa, "local.tmp", "only A")
		write(pb, "draft.tmp", "updated on B")
		write(pb, ".hidden", "only B")
		write(pb, "visible", "from B")
		must(t, b.RequestSync(id))
		must(t, a.RequestSync(id))
		check(pa, "draft.tmp", "original")
		check(pa, "visible", "from B")
		if _, err := os.Stat(filepath.Join(pa, ".hidden")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("downloaded ignored hidden file")
		}
		write(pa, "visible", "from A")
		must(t, a.RequestSync(id))
		must(t, b.RequestSync(id))
		check(pb, "visible", "from A")
		check(pb, "draft.tmp", "updated on B")
		if _, err := os.Stat(filepath.Join(pb, "local.tmp")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("uploaded ignored local file")
		}

		must(t, a.SetIgnoreRules(syncignore.Rules{}))
		must(t, a.RequestSync(id))
		must(t, b.RequestSync(id))
		check(pa, ".hidden", "only B")
		check(pb, "local.tmp", "only A")
		check(pb, "draft.tmp", "updated on B")
	})
	t.Run("selective binding and rejoining on one device", func(t *testing.T) {
		must(t, a.Unbind(id))
		must(t, os.Mkdir(filepath.Join(pb, "reports"), 0700))
		for _, name := range []string{"chosen", "other"} {
			must(t, os.WriteFile(filepath.Join(pb, "reports", name), []byte(name), 0600))
		}
		must(t, b.RequestSync(id))
		original, err := b.LibraryInfo(id)
		must(t, err)
		must(t, a.SetSyncSelection(id, syncignore.Selection{Paths: map[string]bool{"reports/chosen": true}}))
		a, err = newWorkspace(a.root, cli, build.Version, build.Commit)
		must(t, err)
		dir := filepath.Join(root, "partial")
		must(t, os.Mkdir(dir, 0700))
		must(t, os.WriteFile(filepath.Join(dir, "local-only"), []byte("private copy"), 0600))
		a.pick = func() (string, error) { return dir, nil }
		_, err = a.PickDirectory(id)
		must(t, err)
		check, err := a.CheckDirectory(id)
		must(t, err)
		if !check.Empty || !check.Published {
			t.Fatal("unselected local file affected the initial sync preview")
		}
		must(t, a.Bind(id, dir, false))
		read := func(path string) string {
			t.Helper()
			data, err := os.ReadFile(path)
			must(t, err)
			return string(data)
		}
		if read(filepath.Join(dir, "reports", "chosen")) != "chosen" || read(filepath.Join(dir, "local-only")) != "private copy" {
			t.Fatal("binding failed to download the selected file or changed the unselected local file")
		}
		if _, err := os.Stat(filepath.Join(dir, "reports", "other")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("downloaded an unselected sibling")
		}
		must(t, os.WriteFile(filepath.Join(dir, "reports", "chosen"), []byte("edited"), 0600))
		must(t, a.RequestSync(id))
		must(t, b.RequestSync(id))
		if read(filepath.Join(pb, "reports", "chosen")) != "edited" || read(filepath.Join(pb, "reports", "other")) != "other" || read(filepath.Join(pb, "local-only")) == "private copy" {
			t.Fatal("selective upload did not preserve the rest of the library")
		}
		restore, err := a.PreviewRestore(id, original.HeadCommitId, "reports/chosen")
		must(t, err)
		must(t, a.FinishRestore(*restore, true))
		if read(filepath.Join(dir, "reports", "chosen")) != "chosen" || read(filepath.Join(dir, "local-only")) != "private copy" {
			t.Fatal("restoring the selected file disturbed the local projection")
		}
		if _, err := os.Stat(filepath.Join(dir, "reports", "other")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("restoring a selected file also downloaded its unselected sibling")
		}
		must(t, a.SetSyncSelection(id, syncignore.Selection{Paths: map[string]bool{"reports": true}}))
		must(t, a.RequestSync(id))
		if read(filepath.Join(dir, "reports", "other")) != "other" {
			t.Fatal("selecting the parent did not download its other files")
		}
	})
	t.Run("reconnect a replaced folder without publishing deletions", func(t *testing.T) {
		must(t, b.RequestSync(id))
		before, err := b.LibraryInfo(id)
		must(t, err)
		// Keep the original directory alive so recreation cannot reuse its file ID.
		must(t, os.Rename(pb, pb+"-old"))
		for _, want := range []string{"worktree_missing", "worktree_replaced"} {
			if want == "worktree_replaced" {
				must(t, os.Mkdir(pb, 0700))
			}
			err := b.RequestSync(id)
			l := b.Snapshot().Libraries[0]
			if err == nil || err.Error() != want || l.Problem != want || l.Phase != "bound" || l.Pending != "none" || b.autoSyncEnabled(id) {
				t.Fatalf("%s: view=%+v err=%v", want, l, err)
			}
		}
		entries, err := os.ReadDir(pb)
		must(t, err)
		if len(entries) != 0 {
			t.Fatal("retry changed the replacement folder")
		}
		must(t, b.Unbind(id))
		chosen, err := b.PickDirectory(id)
		must(t, err)
		check, err := b.CheckDirectory(id)
		must(t, err)
		if chosen != pb || !check.Empty || !check.Published {
			t.Fatal("replacement folder did not offer a download")
		}
		must(t, b.Bind(id, chosen, false))
		got, err := os.ReadFile(filepath.Join(pb, "1"))
		must(t, err)
		original, err := os.ReadFile(filepath.Join(pb+"-old", "1"))
		must(t, err)
		after, err := b.LibraryInfo(id)
		must(t, err)
		if len(got) == 0 || !slices.Equal(got, original) || before.HeadCommitId != after.HeadCommitId {
			t.Fatal("reconnect did not restore bytes from the unchanged cloud version")
		}
	})
	must(t, a.SetPaused(id, true))
	must(t, a.Unbind(id))
	must(t, a.Logout())
	if a.Snapshot().SignedIn || len(a.Snapshot().Libraries) != 0 {
		t.Fatal("local data visible after logout")
	}
	t.Run("catch up on the next tick when Head advances during download", func(t *testing.T) {
		upstream, err := url.Parse("http://" + addr)
		must(t, err)
		proxy := httputil.NewSingleHostReverseProxy(upstream)
		first := []byte("first publication in the batch")
		base := "/v1/libraries/" + id
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case base + "/head/changes":
				// The checkout result alone must schedule the next round.
				w.WriteHeader(http.StatusNotFound)
				return
			case base + "/blocks/" + object.ID(first):
				// Publish the second file after the subscriber has pinned the first snapshot.
				if err := b.RequestSync(id); err != nil {
					t.Errorf("publish second file: %v", err)
				}
			}
			proxy.ServeHTTP(w, r)
		}))
		defer server.Close()
		c, err := newWorkspace(filepath.Join(root, "subscriber"), cli, build.Version, build.Commit)
		must(t, err)
		_, err = c.StartLogin(server.URL, "desktop-test", pass, "subscriber")
		must(t, err)
		dir := filepath.Join(root, "batch")
		must(t, os.Mkdir(dir, 0700))
		c.pick = func() (string, error) { return dir, nil }
		_, err = c.PickDirectory(id)
		must(t, err)
		must(t, c.Bind(id, dir, false))
		must(t, os.WriteFile(filepath.Join(pb, "first"), first, 0600))
		must(t, b.RequestSync(id))
		must(t, os.WriteFile(filepath.Join(pb, "second"), []byte("second"), 0600))
		defer c.stopWatches()
		c.tick(t.Context(), time.Now())
		if l := c.Snapshot().Libraries[0]; l.Problem != "" || l.LastSuccess != "" {
			t.Fatalf("intermediate checkout: problem=%q last success=%q", l.Problem, l.LastSuccess)
		}
		next := time.Now().Add(time.Second)
		if c.due[id].After(next) {
			t.Fatal("newer Head was delayed by the fallback timer")
		}
		c.tick(t.Context(), next)
		for _, file := range []string{"first", "second"} {
			if fileActivityCount(c, "download", "added", file) != 1 {
				t.Fatalf("missing or duplicate download on the next tick: %s", file)
			}
		}
		latest, err := c.LibraryInfo(id)
		must(t, err)
		if c.states[id].SyncBase != latest.HeadCommitId || c.data.LastSuccess[id] == "" {
			t.Fatal("did not catch up before the fallback poll")
		}
	})
	t.Run("cloud actions honor snapshot and owner marks", func(t *testing.T) {
		s := makeDevice("files")
		must(t, s.CreateLibrary("云端文件", 0, 0))
		var lib string
		for key, name := range s.data.Names {
			if name == "云端文件" {
				lib = key
			}
		}
		must(t, s.ChangeFiles(lib, FileAction{Action: "mkdir", Directory: ".", Name: "收件"}))
		root, err := s.Files(lib, "", ".", 0, "name")
		must(t, err)
		must(t, s.FolderAppearance(lib, root.CommitId, "收件", "green:work"))
		must(t, s.MarkFile(lib, "收件", "favorite"))
		must(t, s.MarkFile(lib, "收件", "visit"))
		marks, err := s.FileMarks(lib)
		must(t, err)
		if len(marks) != 1 || !marks[0].Favorite || marks[0].Visited == 0 || marks[0].Appearance != "green:work" {
			t.Fatal("missing mark")
		}
		copy := FileAction{Action: "copy", Directory: ".", Names: []string{"收件"}, Destination: ".", KeepBoth: true, CommitId: root.CommitId}
		must(t, s.ChangeFiles(lib, copy))
		if err := s.FolderAppearance(lib, root.CommitId, "收件", ""); err == nil {
			t.Fatal("changed folder appearance at stale snapshot")
		}
		if err := s.ChangeFiles(lib, copy); err == nil {
			t.Fatal("stale snapshot accepted")
		}
		root, err = s.Files(lib, "", ".", 0, "name")
		must(t, err)
		folders, err := s.DestinationFolders(lib, root.CommitId, ".", 0)
		must(t, err)
		if len(folders.Entries) != 2 {
			t.Fatal("copy missing")
		}
		must(t, s.ChangeFiles(lib, FileAction{Action: "delete", Directory: ".", Names: []string{folders.Entries[0].Name, folders.Entries[1].Name}, CommitId: root.CommitId}))
		marks, err = s.FileMarks(lib)
		must(t, err)
		if len(marks) != 0 {
			t.Fatal("deleted paths still bookmarked")
		}
	})
	t.Run("relogin refreshes multiple bindings independently", func(t *testing.T) {
		s := makeDevice("many")
		var ids []string
		for i := range 6 {
			name := fmt.Sprintf("multi-%d", i)
			must(t, s.CreateLibrary(name, 0, 0))
			for key, value := range s.data.Names {
				if value == name {
					ids = append(ids, key)
				}
			}
			folder := filepath.Join(root, name)
			must(t, os.Mkdir(folder, 0700))
			s.pick = func() (string, error) { return folder, nil }
			chosen, err := s.PickDirectory(ids[i])
			must(t, err)
			must(t, s.Bind(ids[i], chosen, false))
		}
		must(t, s.SetPaused(ids[1], true))
		must(t, os.Rename(s.bound[ids[0]].Worktree, filepath.Join(root, "moved")))
		must(t, s.query(nil, s.token, "logout", "--server", s.active.Server, "--token-stdin"))
		_, err := s.StartLogin("http://"+addr, "desktop-test", pass, "many")
		must(t, err)
		if !strings.Contains(s.notice, "multi-0") || s.autoSyncEnabled(ids[1]) {
			t.Fatal("expected one missing worktree and an unchanged pause")
		}
		for _, key := range ids[1:] {
			must(t, s.RequestSync(key))
		}
	})
}
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func TestLocalOfficePreview(t *testing.T) {
	root := "../internal/officepreview/testdata"
	word, err := localPreview(root, "sample.docx")
	must(t, err)
	if !strings.Contains(word.Content, "<b>原文</b>") || word.ModifiedAt == "" {
		t.Fatal("missing document text or local file metadata")
	}
	book, err := localPreview(root, "sample.xlsx")
	must(t, err)
	if len(book.Sheets) != 2 || book.Sheets[1].Name != "汇总" || book.Sheets[1].Rows[0][0] != "42" {
		t.Fatal("missing worksheet or saved formula result")
	}
}

func TestLocalDocumentAndReveal(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	s := &Workspace{active: account{UserID: "owner"}, bound: map[string]library{"lib": {Phase: "bound", Worktree: dir}}}
	var opened string
	s.open = func(p string) error { opened = p; return nil }
	s.reveal = s.open
	for _, name := range []string{"note.md", "app.sh"} {
		must(t, os.WriteFile(filepath.Join(dir, name), []byte("test"), 0600))
	}
	must(t, s.OpenLocalDocument("lib", "note.md"))
	if opened != filepath.Join(dir, "note.md") {
		t.Fatal("wrong document")
	}
	if s.OpenLocalDocument("lib", "app.sh") == nil || s.RevealLocal("lib", "../outside") == nil {
		t.Fatal("accepted unsupported or external target")
	}
	must(t, s.RevealLocal("lib", "app.sh"))
	if opened != filepath.Join(dir, "app.sh") {
		t.Fatal("wrong reveal target")
	}
}

func TestActivityRetention(t *testing.T) {
	s := &Workspace{}
	for i := range 240 {
		s.activity("a", "completed", time.Unix(int64(i), 0))
	}
	last := Activity{LibraryID: "a", Kind: "file_changed", Direction: "download", Change: "updated", Path: "目录/记录.txt"}
	s.appendActivity(last)
	if len(s.data.Activity) != 200 || s.data.Activity[0].Time != time.Unix(41, 0).UTC().Format(time.RFC3339Nano) || s.data.Activity[199] != last {
		t.Fatal("mixed activity retention is not bounded")
	}
}

func TestFileActivityPathValidationAndLegacyProfile(t *testing.T) {
	var old profile
	must(t, json.Unmarshal([]byte(`{"Activity":[{"Time":"2026-01-02T03:04:05Z","LibraryID":"a","Kind":"completed"}]}`), &old))
	if len(old.Activity) != 1 || old.Activity[0].Kind != "completed" || old.Activity[0].Path != "" {
		t.Fatalf("old activity does not decode: %+v", old.Activity)
	}
	if !validFileActivity("upload", "added", "目录/计划.txt") {
		t.Fatal("rejected canonical relative path")
	}
	for _, path := range []string{"", ".", "/private/file", "../outside", `C:\private\file`, ".filecloud-internal-checkout-123"} {
		if validFileActivity("upload", "added", path) {
			t.Errorf("accepted non-protocol activity path %q", path)
		}
	}
	if validFileActivity("unknown", "added", "file.txt") || validFileActivity("download", "unknown", "file.txt") {
		t.Fatal("accepted unknown activity type")
	}
}
