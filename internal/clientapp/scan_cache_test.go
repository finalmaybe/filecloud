package clientapp

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mingming-cn/filecloud/internal/object"
)

func TestSyncReusesOnlyVerifiedUnchangedFiles(t *testing.T) {
	env, dir, tree, otherDir, otherTree := newEmptySyncPair(t)
	// Start with an existing v29 binding and no verification records.
	db, err := openClientDB(filepath.Join(dir, _clientDatabaseName), false)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`DROP TABLE checkout_delta_plans; DROP TABLE scan_file_cache; DELETE FROM client_schema_migrations WHERE version>=30`)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(tree, "large")
	data := make([]byte, object.MaxBlockSize+1)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	syncAndCountReads := func(want int) {
		t.Helper()
		reads := 0
		err := runLibraryWithConfig(t.Context(), []string{"sync", "--client-dir", dir, "--worktree", tree},
			nil, io.Discard, io.Discard, libraryClientConfig{
				checkFilesystem: func(*os.File) error { return nil },
				scanFault: func(event scanFault) error {
					if event.path == "large" && (event.phase == "after-file-read-1" || event.phase == "after-file-read-2") {
						reads++
					}
					return nil
				},
			})
		if err != nil || reads != want {
			t.Fatalf("large file reads=%d, want %d: %v", reads, want, err)
		}
	}
	syncAndCountReads(2)
	syncAndCountReads(0)
	writeLibraryIgnoreFile(t, filepath.Join(tree, "note"), "new")
	syncAndCountReads(0)
	initial := readTestBinding(t, dir, tree)
	for _, query := range []string{`UPDATE scan_file_cache SET file_data=x'00'`, `UPDATE scan_file_cache SET verified_at=0`} {
		db, err := openClientDB(filepath.Join(dir, _clientDatabaseName), false)
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec(query)
		db.Close()
		if err != nil {
			t.Fatal(err)
		}
		syncAndCountReads(2)
		syncAndCountReads(0)
	}
	if readTestBinding(t, dir, tree) != initial {
		t.Fatal("cache rebuild published a change")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] = 1
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, time.Now(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	syncAndCountReads(2)
	if err := syncTestWorktree(t, otherDir, otherTree); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(otherTree, "large")); err != nil || !bytes.Equal(got, data) {
		t.Fatal("same-size change with restored mtime did not reach the other device", err)
	}
	assertTestConverged(t, env, dir, tree)
}

func TestScanCacheRejectsSubstitutedBlockID(t *testing.T) {
	_, dir, tree, _, _ := newEmptySyncPair(t)
	writeLibraryIgnoreFile(t, filepath.Join(tree, "note"), "original")
	if err := syncTestWorktree(t, dir, tree); err != nil {
		t.Fatal(err)
	}
	db, err := openClientDB(filepath.Join(dir, _clientDatabaseName), false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	result, err := db.Exec(`UPDATE scan_file_cache SET file_data=? WHERE path='note' AND length(file_data)=64`, []byte(object.ID([]byte("replaced"))))
	if err != nil {
		t.Fatal(err)
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		t.Fatal("missing compact verification record", err)
	}
	before := readTestBinding(t, dir, tree)
	if err := syncTestWorktree(t, dir, tree); err != nil {
		t.Fatal(err)
	}
	var block []byte
	if err := db.QueryRow(`SELECT file_data FROM scan_file_cache WHERE path='note'`).Scan(&block); err != nil {
		t.Fatal(err)
	}
	if string(block) != object.ID([]byte("original")) || readTestBinding(t, dir, tree) != before {
		t.Fatal("substituted block was not repaired from disk against the original baseline")
	}
}

func TestSyncRechecksOnlyHintedSubtree(t *testing.T) {
	_, dir, tree, _, _ := newEmptySyncPair(t)
	for _, path := range []string{"docs/note", "docset/note"} {
		writeLibraryIgnoreFile(t, filepath.Join(tree, path), "small file")
	}
	if err := syncTestWorktree(t, dir, tree); err != nil {
		t.Fatal(err)
	}
	reads := map[string]int{}
	err := runLibraryWithConfig(t.Context(), []string{"sync", "--client-dir", dir, "--worktree", tree, "--changed-paths-stdin"},
		strings.NewReader(`["docs"]`), io.Discard, io.Discard, libraryClientConfig{
			checkFilesystem: func(*os.File) error { return nil },
			scanFault: func(event scanFault) error {
				if event.phase == "after-file-read-1" {
					reads[event.path]++
				}
				return nil
			},
		})
	if err != nil || len(reads) != 1 || reads["docs/note"] != 1 {
		t.Fatalf("unexpected full reads: %v, %v", reads, err)
	}
}

func TestStaleScanCacheReplansBeforeRemoteInstall(t *testing.T) {
	for _, change := range []string{"replace", "replace and add"} {
		t.Run(change, func(t *testing.T) {
			env, a, tree, b, peer, _, _ := newSyncPair(t)
			if err := syncTestWorktree(t, a, tree); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(tree, "base")
			before, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			writeLibraryIgnoreFile(t, path, "mine")
			if err := os.Chtimes(path, before.ModTime(), before.ModTime()); err != nil {
				t.Fatal(err)
			}
			writeLibraryIgnoreFile(t, filepath.Join(peer, "base"), "peer")
			if change == "replace and add" {
				writeLibraryIgnoreFile(t, filepath.Join(peer, "extra"), "extra")
			}
			if err := syncTestWorktree(t, b, peer); err != nil {
				t.Fatal(err)
			}
			// Simulate a stale cached FileId whose stamp still matches the file.
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			state, err := stateOf(f)
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
			db, err := openClientDB(filepath.Join(a, _clientDatabaseName), false)
			if err != nil {
				t.Fatal(err)
			}
			result, err := db.Exec(`UPDATE scan_file_cache SET stamp=? WHERE path='base'`, scanStamp(state))
			db.Close()
			if err != nil {
				t.Fatal(err)
			}
			if count, err := result.RowsAffected(); err != nil || count != 1 {
				t.Fatal("missing warm small file", err)
			}
			if err := syncTestWorktree(t, a, tree); err != nil {
				t.Fatal(err)
			}
			assertTestConverged(t, env, a, tree)
			checkLibraryIgnoreFile(t, path, "peer")
			copies, err := filepath.Glob(filepath.Join(tree, "*Filecloud conflict*"))
			if err != nil || len(copies) != 1 {
				t.Fatalf("missing local conflict copy: %v %v", copies, err)
			}
			checkLibraryIgnoreFile(t, copies[0], "mine")
		})
	}
}

func TestSyncRechecksWarmFileBeforePublication(t *testing.T) {
	state := newImportedBinding(t)
	path := filepath.Join(state.worktree, "large")
	data := make([]byte, 128<<10)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := syncTestWorktree(t, state.clientDir, state.worktree); err != nil {
		t.Fatal(err)
	}
	before := restoreTestHead(t, state)
	writeLibraryIgnoreFile(t, filepath.Join(state.worktree, "local"), "changed")
	changed := false
	err := runLibraryWithConfig(t.Context(), []string{"sync", "--client-dir", state.clientDir, "--worktree", state.worktree}, nil, io.Discard, io.Discard,
		libraryClientConfig{checkFilesystem: func(*os.File) error { return nil }, beforeHeadCAS: func() error {
			changed = true
			data[0] = 1
			return os.WriteFile(path, data, 0600)
		}})
	if !changed || err == nil || restoreTestHead(t, state) != before {
		t.Fatalf("published despite a concurrent change: %v", err)
	}
}
