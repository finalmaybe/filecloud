package clientapp

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestSyncMappedWritesOnSameDirtyPage(t *testing.T) {
	// tmpfs does not write-protect dirty pages on fsync like the supported ext4 volume.
	dir, err := os.MkdirTemp(".", ".mmap-sync-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	local, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", local)
	_, state, tree, otherState, otherTree := newEmptySyncPair(t)
	f, err := os.Create(filepath.Join(tree, "mapped"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	const size = 128 << 10
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	mapped, err := unix.Mmap(int(f.Fd()), 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Munmap(mapped)
	for i := byte(1); i <= 3; i++ {
		mapped[0] = i
		if err := syncTestWorktree(t, state, tree); err != nil {
			t.Fatal(err)
		}
		if err := syncTestWorktree(t, otherState, otherTree); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(otherTree, "mapped"))
		if err != nil || len(data) != size || data[0] != i {
			t.Fatalf("mapped write %d did not reach the second device: %v", i, err)
		}
	}
}
