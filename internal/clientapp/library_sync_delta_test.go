package clientapp

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func newMixedCheckout(t *testing.T) fileReplacementTestPair {
	t.Helper()
	pair := newFileReplacementTestPair(t)
	root := pair.publisherTree
	writeLibraryIgnoreFile(t, filepath.Join(root, "base"), "updated")
	writeLibraryIgnoreFile(t, filepath.Join(root, replacementNestedFile), "incoming updated")
	writeLibraryIgnoreFile(t, filepath.Join(root, "docs/new/deep/added"), "added")
	if err := os.Rename(filepath.Join(root, "docs/inbox/child"), filepath.Join(root, "elsewhere/moved")); err != nil {
		t.Fatal(err)
	}
	if err := syncTestWorktreeConfirmingDeletes(t, pair.publisherDir, root); err != nil {
		t.Fatal(err)
	}
	return pair
}

func TestMixedCheckoutKeepsSiblingsAndRestarts(t *testing.T) {
	for _, test := range []struct{ name, phase, op, kind, role, target string }{
		{name: "normal"},
		{"capture", fsPhasePreBase, fsOpRename, "Directory", "capture-directory", ""},
		{"install", fsPhasePreBase, fsOpRename, "File", "", "incoming"},
		{"cleanup", fsPhasePostBase, fsOpRmdir, "Directory", "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			pair := newMixedCheckout(t)
			before := fileReplacementTestStats(t, pair.subscriberTree, []string{"docs/inbox/sibling", "elsewhere/keep"})
			if test.phase != "" {
				cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestPublicSyncFSActionCrashHelper$")
				cmd.Env = append(os.Environ(), "FILECLOUD_PUBLIC_SYNC_HELPER=1",
					"FILECLOUD_PUBLIC_CRASH_CLIENT="+pair.subscriberDir, "FILECLOUD_PUBLIC_CRASH_WORKTREE="+pair.subscriberTree,
					"FILECLOUD_PUBLIC_CRASH_POINT=after_action", "FILECLOUD_PUBLIC_CRASH_PHASE="+test.phase,
					"FILECLOUD_PUBLIC_CRASH_OP="+test.op, "FILECLOUD_PUBLIC_CRASH_KIND="+test.kind,
					"FILECLOUD_PUBLIC_CRASH_ROLE="+test.role, "FILECLOUD_PUBLIC_CRASH_TARGET="+test.target)
				assertProcessSIGKILL(t, cmd.Run())
				if countClientRows(t, pair.subscriberDir, "checkout_delta_plans", pair.subscriberTree) != 1 {
					t.Fatal("missing durable delta scope")
				}
				assertFileReplacementTestInodes(t, pair.subscriberTree, before, "")
			}
			var captures []string
			err := pair.run(t, "sync", libraryClientConfig{afterSyncRecoveryRegistered: func(path string) error {
				captures = append(captures, path)
				return nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			if test.phase == "" && !slices.Equal(captures, []string{"base", "docs/inbox/child", replacementNestedFile}) {
				t.Fatalf("unexpected recovery set: %v", captures)
			}
			assertFileReplacementTestInodes(t, pair.subscriberTree, before, "")
			assertTestConverged(t, pair.environment, pair.subscriberDir, pair.subscriberTree)
			pair.assertNoFollowupPublication(t)
		})
	}
}

func TestMixedCheckoutRollback(t *testing.T) {
	for _, stage := range []string{"during capture", "after install", "concurrent save", "save on restart"} {
		t.Run(stage, func(t *testing.T) {
			pair := newMixedCheckout(t)
			base := readTestBinding(t, pair.subscriberDir, pair.subscriberTree)
			before := fileReplacementTestStats(t, pair.subscriberTree, []string{"docs/inbox/sibling", "elsewhere/keep"})
			stop := errors.New("interrupted batch")
			config := libraryClientConfig{}
			switch stage {
			case "during capture":
				config.afterSyncRecoveryRename = func(_, _ string) error { return stop }
			case "after install":
				config.afterCheckoutInstall = func(path, _ string) error {
					if path == "docs/new/deep/added" {
						return stop
					}
					return nil
				}
			default:
				config.beforeFinalize = func() error {
					writeLibraryIgnoreFile(t, filepath.Join(pair.subscriberTree, replacementNestedFile), "draft")
					if stage == "save on restart" {
						return stop
					}
					return nil
				}
			}
			err := pair.run(t, "sync", config)
			if stage != "concurrent save" && !errors.Is(err, stop) {
				t.Fatalf("did not reach interruption: %v", err)
			}
			if stage == "save on restart" {
				err = pair.run(t, "sync", libraryClientConfig{})
			}
			if stage == "concurrent save" || stage == "save on restart" {
				if err == nil || readTestBinding(t, pair.subscriberDir, pair.subscriberTree) != base || countClientRows(t, pair.subscriberDir, "pending_checkouts", pair.subscriberTree) != 0 {
					t.Fatalf("did not roll back the changed installation: %v", err)
				}
				checkLibraryIgnoreFile(t, filepath.Join(pair.subscriberTree, replacementNestedFile), "incoming original")
				findFileReplacementSave(t, filepath.Join(pair.subscriberTree, "docs/inbox"), "draft")
			} else {
				if err := pair.run(t, "unbind", libraryClientConfig{}); err != nil {
					t.Fatal(err)
				}
				if scanTestRoot(t, pair.subscriberTree) != base.SyncBaseRoot {
					t.Fatal("rollback did not restore the previous tree")
				}
			}
			assertFileReplacementTestInodes(t, pair.subscriberTree, before, "")
			assertNoSyncInternalPaths(t, pair.subscriberTree)
		})
	}
}

func TestDeleteOnlyCheckoutResumesWithoutInstallIntents(t *testing.T) {
	pair := newFileReplacementTestPair(t)
	if err := os.Remove(filepath.Join(pair.publisherTree, "base")); err != nil {
		t.Fatal(err)
	}
	if err := syncTestWorktreeConfirmingDeletes(t, pair.publisherDir, pair.publisherTree); err != nil {
		t.Fatal(err)
	}
	stop := errors.New("before finalize")
	if err := pair.run(t, "sync", libraryClientConfig{beforeFinalize: func() error { return stop }}); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if countClientRows(t, pair.subscriberDir, "checkout_paths", pair.subscriberTree) != 0 {
		t.Fatal("unrelated paths scheduled for installation")
	}
	pair.syncSubscriber(t)
	assertTestConverged(t, pair.environment, pair.subscriberDir, pair.subscriberTree)
	pair.assertNoFollowupPublication(t)
}
