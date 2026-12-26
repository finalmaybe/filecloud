package clientapp

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/mingming-cn/filecloud/internal/object"
)

// Seed from the receiver: uploading the baseline doesn't populate its block cache.
func largeReplacementPair(t *testing.T) (fileReplacementTestPair, []byte) {
	t.Helper()
	env, pub, publisher, sub, subscriber := newEmptySyncPair(t)
	pair := fileReplacementTestPair{env, pub, publisher, sub, subscriber}
	data := make([]byte, 4*object.MaxBlockSize+137)
	for i := 0; i < len(data); i += object.MaxBlockSize {
		data[i] = byte(i/object.MaxBlockSize + 1)
	}
	if err := os.WriteFile(filepath.Join(subscriber, "large"), data, 0600); err != nil {
		t.Fatal(err)
	}
	pair.syncSubscriber(t)
	pair.syncPublisher(t)
	data[2*object.MaxBlockSize+17]++
	if err := os.WriteFile(filepath.Join(publisher, "large"), data, 0600); err != nil {
		t.Fatal(err)
	}
	pair.syncPublisher(t)
	return pair, data
}

func TestLargeReplacementReusesLocalBlocks(t *testing.T) {
	for _, scenario := range []string{"resume partial", "unbind partial", "resume installed"} {
		t.Run(scenario, func(t *testing.T) {
			pair, data := largeReplacementPair(t)
			checkCache := func() {
				t.Helper()
				for start := 0; start < len(data); start += object.MaxBlockSize {
					id := object.ID(data[start:min(len(data), start+object.MaxBlockSize)])
					_, err := os.Stat(filepath.Join(pair.subscriberDir, "objects", "blocks", id[:2], id[2:]))
					if start == 2*object.MaxBlockSize {
						if err != nil {
							t.Fatalf("changed block not prefetched: %v", err)
						}
					} else if !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("unchanged block at %d was copied to the cache: %v", start, err)
					}
				}
			}
			stop := errors.New("stop before capture or after install")
			var temp string
			err := pair.run(t, "sync", libraryClientConfig{
				beforeCheckoutFileWrite: func(_, name string) error {
					temp = filepath.Join(pair.subscriberTree, name)
					if scenario != "resume installed" {
						return stop
					}
					return nil
				},
				afterCheckoutInstall: func(_, _ string) error { return stop },
			})
			if !errors.Is(err, stop) || temp == "" {
				t.Fatalf("interrupted replacement: %v", err)
			}
			checkCache()
			if scenario != "resume installed" {
				prefix := bytes.Clone(data[:object.MaxBlockSize+21])
				if scenario == "unbind partial" {
					prefix[len(prefix)-1]++
					if err := os.WriteFile(temp, prefix, 0600); err != nil {
						t.Fatal(err)
					}
					if err := pair.run(t, "unbind", libraryClientConfig{}); err == nil {
						t.Fatal("discarded another writer's partial block")
					}
					if got, err := os.ReadFile(temp); err != nil || !bytes.Equal(got, prefix) {
						t.Fatal("changed temporary file not preserved")
					}
					prefix[len(prefix)-1]--
				}
				if err := os.WriteFile(temp, prefix, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "unbind partial" {
				if err := pair.run(t, "unbind", libraryClientConfig{}); err != nil {
					t.Fatal(err)
				}
				data[2*object.MaxBlockSize+17]--
			} else {
				pair.syncSubscriber(t)
				checkCache()
				pair.assertNoFollowupPublication(t)
			}
			if got, err := os.ReadFile(filepath.Join(pair.subscriberTree, "large")); err != nil || !bytes.Equal(got, data) {
				t.Fatal("replacement bytes differ")
			}
			assertNoSyncInternalPaths(t, pair.subscriberTree)
		})
	}
}

func TestLargeReplacementPreservesZeroExtents(t *testing.T) {
	pair, data := largeReplacementPair(t)
	clear(data[object.MaxBlockSize : 2*object.MaxBlockSize])
	data[3*object.MaxBlockSize-1] = 9
	clear(data[4*object.MaxBlockSize:])
	if err := os.WriteFile(filepath.Join(pair.publisherTree, "large"), data, 0600); err != nil {
		t.Fatal(err)
	}
	pair.syncPublisher(t)
	pair.syncSubscriber(t)
	got, err := os.ReadFile(filepath.Join(pair.subscriberTree, "large"))
	if err != nil || !bytes.Equal(data, got) {
		t.Fatalf("sparse replacement content or final length changed: %v", err)
	}
	pair.assertNoFollowupPublication(t)
}

func TestLargeReplacementDetectsSameSizeSave(t *testing.T) {
	for _, stage := range []string{"staging", "before commit", "before unlink"} {
		t.Run(stage, func(t *testing.T) {
			pair, _ := largeReplacementPair(t)
			base := readTestBinding(t, pair.subscriberDir, pair.subscriberTree)
			var edited string
			save := func(name string) error {
				edited = filepath.Join(pair.subscriberTree, name)
				info, err := os.Stat(edited)
				if err != nil {
					return err
				}
				file, err := os.OpenFile(edited, os.O_WRONLY, 0)
				if err != nil {
					return err
				}
				_, err = file.WriteAt([]byte("draft"), 0)
				return errors.Join(err, file.Close(), os.Chtimes(edited, info.ModTime(), info.ModTime()))
			}
			var recovery string
			err := pair.run(t, "sync", libraryClientConfig{
				beforeCheckoutFileWrite: func(path, _ string) error {
					if stage == "staging" {
						return save(path)
					}
					return nil
				},
				afterSyncRecoveryRename: func(_, name string) error { recovery = name; return nil },
				fsTransactionFault: func(point string) error {
					if stage == "before commit" && point == "before_base_commit" {
						return save(recovery)
					}
					return nil
				},
				fsActionFault: func(point string, a fsAction) error {
					if stage == "before unlink" && point == "before_action" && a.Op == fsOpUnlink && a.Phase == fsPhasePostBase {
						return save(a.Source)
					}
					return nil
				},
			})
			if err == nil || edited == "" {
				t.Fatalf("missed local edit: %v", err)
			}
			if stage != "before unlink" && readTestBinding(t, pair.subscriberDir, pair.subscriberTree) != base {
				t.Fatal("advanced Sync Base over a local save")
			}
			if got, err := os.ReadFile(edited); err != nil || !bytes.HasPrefix(got, []byte("draft")) {
				t.Fatalf("local save lost: %v", err)
			}
		})
	}
}
