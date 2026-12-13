package clientapp

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestSyncFileAdditionsKeepExistingFiles(t *testing.T) {
	for _, mode := range []string{"normal", "resume", "unbind", "concurrent edit"} {
		t.Run(mode, func(t *testing.T) {
			pair := newFileReplacementTestPair(t)
			if mode != "normal" {
				setLibraryIgnoreRules(t, `{"Patterns":["*.tmp"]}`)
				writeLibraryIgnoreFile(t, filepath.Join(pair.subscriberTree, "docs/inbox/local.tmp"), "ignored")
			}
			before := fileReplacementTestStats(t, pair.subscriberTree, []string{"base", "docs/inbox/sibling", "elsewhere/keep"})
			added := []string{"docs/inbox/first", "docs/inbox/second", "third"}
			for _, path := range added {
				writeLibraryIgnoreFile(t, filepath.Join(pair.publisherTree, path), path)
			}
			pair.syncPublisher(t)
			stop := errors.New("interrupt after first install")
			var installed []string
			config := libraryClientConfig{
				afterSyncRecoveryRegistered: func(path string) error {
					t.Fatalf("captured unchanged path %s", path)
					return nil
				},
				afterCheckoutInstall: func(path, _ string) error {
					installed = append(installed, path)
					if mode == "resume" || mode == "unbind" {
						return stop
					}
					return nil
				},
			}
			if mode == "concurrent edit" {
				config.beforeFinalize = func() error {
					return os.WriteFile(filepath.Join(pair.subscriberTree, "base"), []byte("local edit"), 0600)
				}
			}
			err := pair.run(t, "sync", config)
			switch mode {
			case "resume", "unbind":
				if !errors.Is(err, stop) {
					t.Fatalf("interrupted checkout: %v", err)
				}
				if mode == "unbind" {
					err = pair.run(t, "unbind", libraryClientConfig{})
				} else {
					err = pair.run(t, "sync", libraryClientConfig{})
				}
			case "concurrent edit":
				if err == nil || countClientRows(t, pair.subscriberDir, "pending_checkouts", pair.subscriberTree) != 0 {
					t.Fatalf("expected rollback after concurrent edit, got %v", err)
				}
				checkLibraryIgnoreFile(t, filepath.Join(pair.subscriberTree, "base"), "local edit")
				delete(before, "base")
				err = nil
			case "normal":
				if !slices.Equal(installed, added) {
					t.Fatalf("installed %v, want %v", installed, added)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			assertFileReplacementTestInodes(t, pair.subscriberTree, before, "")
			if mode != "normal" {
				checkLibraryIgnoreFile(t, filepath.Join(pair.subscriberTree, "docs/inbox/local.tmp"), "ignored")
			}
			for _, path := range added {
				file := filepath.Join(pair.subscriberTree, path)
				if mode == "unbind" || mode == "concurrent edit" {
					if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("unexpected file after rollback: %s, %v", path, err)
					}
				} else {
					checkLibraryIgnoreFile(t, file, path)
				}
			}
			if mode == "normal" || mode == "resume" {
				pair.assertNoFollowupPublication(t)
			}
		})
	}
}
