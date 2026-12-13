package clientapp

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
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
	"github.com/mingming-cn/filecloud/internal/object"
)

// Start with identical worktrees but no checkout object cache on the receiving
// client, as after binding an existing local folder. Change one file upstream.
func coldCheckoutFixture(t testing.TB, files int, latency time.Duration, move bool) func() int64 {
	t.Helper()
	env := newLibraryCLIEnvironment(t, libraryapi.Config{})
	var measuring atomic.Bool
	var requests atomic.Int64
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if measuring.Load() {
			if move && (strings.Contains(r.URL.Path, "/objects/files/") || strings.Contains(r.URL.Path, "/blocks/")) {
				t.Error("downloaded locally available file data during move")
			}
			requests.Add(1)
			time.Sleep(latency)
		}
		env.handler.ServeHTTP(w, r)
	}))
	t.Cleanup(proxy.Close)
	pub, sub := t.TempDir(), t.TempDir()
	pubDir, subDir := filepath.Join(t.TempDir(), "client"), filepath.Join(t.TempDir(), "client")
	mtime := time.Unix(1700000000, 0)
	data := make([]byte, 4096)
	var original string
	for i := range files {
		binary.BigEndian.PutUint64(data, uint64(i))
		if i == 0 {
			original = string(data)
		}
		for _, tree := range []string{pub, sub} {
			name := filepath.Join(tree, fmt.Sprintf("file-%04d", i))
			if err := os.WriteFile(name, data, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(name, mtime, mtime); err != nil {
				t.Fatal(err)
			}
		}
	}
	run := func(args []string, out io.Writer) {
		t.Helper()
		if err := runTest(t.Context(), args, strings.NewReader(env.token+"\n"), out, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	run(append(bindArgs(pubDir, env.server.URL, testClientLibraryID, pub, testClientDeviceID), "--import-local"), io.Discard)
	args := bindArgs(subDir, proxy.URL, testClientLibraryID, sub, testOtherDeviceID)
	var preview bytes.Buffer
	run(append(args, "--preview-merge"), &preview)
	var plan folderMergePreview
	if err := json.Unmarshal(preview.Bytes(), &plan); err != nil || !plan.Identical {
		t.Fatalf("folder preview: %v, identical=%v", err, plan.Identical)
	}
	run(append(args, "--merge-existing", plan.Candidate), io.Discard)
	name, want := "file-0000", "new version"
	if move {
		name, want = "nested/moved", original
		if err := os.Mkdir(filepath.Join(pub, "nested"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(pub, "file-0000"), filepath.Join(pub, name)); err != nil {
			t.Fatal(err)
		}
	} else if err := os.WriteFile(filepath.Join(pub, name), []byte(want), 0600); err != nil {
		t.Fatal(err)
	}
	run([]string{"library", "sync", "--client-dir", pubDir, "--worktree", pub}, io.Discard)
	return func() int64 {
		measuring.Store(true)
		run([]string{"library", "sync", "--client-dir", subDir, "--worktree", sub}, io.Discard)
		measuring.Store(false)
		if got, err := os.ReadFile(filepath.Join(sub, name)); err != nil || string(got) != want {
			t.Fatalf("checked out %q, err=%v", got, err)
		}
		return requests.Load()
	}
}

func TestColdCheckoutMoveReusesLocalBlocks(t *testing.T) {
	coldCheckoutFixture(t, 16, 0, true)()
}

func TestColdCheckoutTransfersOnlyChangedFile(t *testing.T) {
	for _, rules := range []string{`{}`, `{"Patterns":["*.tmp"]}`} {
		t.Run(rules, func(t *testing.T) {
			setLibraryIgnoreRules(t, rules)
			sync := coldCheckoutFixture(t, 16, 0, false)
			// Head, Commit, Directory, changed File and Block are constant-size work.
			if requests := sync(); requests > 10 {
				t.Errorf("single-file update used %d HTTP requests for 16 files", requests)
			}
		})
	}
}

func TestSyncPrefetchFailureLeavesWorktreeIntact(t *testing.T) {
	for _, full := range []bool{false, true} {
		t.Run(fmt.Sprintf("full=%v", full), func(t *testing.T) {
			pair := newFileReplacementTestPair(t)
			if full {
				writeLibraryIgnoreFile(t, filepath.Join(pair.publisherTree, "added"), "addition")
			}
			pair.publishReplacement(t)
			block := serverObjectPath(pair.environment, "blocks", object.ID([]byte("remote")))
			if err := os.WriteFile(block, []byte("broken"), 0600); err != nil {
				t.Fatal(err)
			}
			before := readTestBinding(t, pair.subscriberDir, pair.subscriberTree)
			if err := syncTestWorktree(t, pair.subscriberDir, pair.subscriberTree); err == nil || !strings.Contains(err.Error(), "failed verification") {
				t.Fatalf("corrupt required block: %v", err)
			}
			if readTestBinding(t, pair.subscriberDir, pair.subscriberTree) != before || scanTestRoot(t, pair.subscriberTree) != before.SyncBaseRoot {
				t.Fatal("failed prefetch changed binding or files")
			}
			for _, table := range []string{"checkout_paths", "sync_recoveries", "fs_actions"} {
				if n := countClientRows(t, pair.subscriberDir, table, pair.subscriberTree); n != 0 {
					t.Errorf("failed prefetch left %d rows in %s", n, table)
				}
			}
			if err := os.WriteFile(block, []byte("remote"), 0600); err != nil {
				t.Fatal(err)
			}
			pair.syncSubscriber(t)
			assertTestConverged(t, pair.environment, pair.subscriberDir, pair.subscriberTree)
		})
	}
}

func TestSyncRechecksReplacementIdentityAfterDownload(t *testing.T) {
	pair := newFileReplacementTestPair(t)
	writeLibraryIgnoreFile(t, filepath.Join(pair.publisherTree, "base"), "remote")
	pair.syncPublisher(t)
	target := filepath.Join(pair.subscriberTree, "base")
	old := fileReplacementTestStat(t, pair.subscriberTree, "base")
	err := pair.run(t, "sync", libraryClientConfig{beforeSyncRecoveryPrepare: func() error {
		// Same content and protocol mtime, but a different inode than the download plan pinned.
		tmp := filepath.Join(pair.subscriberTree, "new-base")
		if err := os.WriteFile(tmp, []byte("base"), 0600); err != nil {
			return err
		}
		if err := os.Chtimes(tmp, old.ModTime(), old.ModTime()); err != nil {
			return err
		}
		return os.Rename(tmp, target)
	}})
	if err == nil || !strings.Contains(err.Error(), "changed during checkout download") {
		t.Fatalf("changed identity: %v", err)
	}
	checkLibraryIgnoreFile(t, target, "base")
	if n := countClientRows(t, pair.subscriberDir, "pending_checkouts", pair.subscriberTree); n != 0 {
		t.Fatalf("stale checkout retained %d pending plans", n)
	}
	pair.syncSubscriber(t)
	checkLibraryIgnoreFile(t, target, "remote")
}

func BenchmarkSyncColdSingleFileUpdate(b *testing.B) {
	for _, delay := range []time.Duration{0, 20 * time.Millisecond} {
		b.Run(delay.String(), func(b *testing.B) {
			var total int64
			for range b.N {
				b.StopTimer()
				sync := coldCheckoutFixture(b, 1000, delay, false)
				b.StartTimer()
				total += sync()
			}
			b.ReportMetric(float64(total)/float64(b.N), "HTTP-requests/op")
		})
	}
}
