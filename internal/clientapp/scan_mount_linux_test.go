//go:build linux

package clientapp

import (
	"errors"
	"golang.org/x/sys/unix"
	"os"
	"testing"
)

func TestScanChildRejectsMountBoundary(t *testing.T) {
	root, err := os.Open("/")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	fd, err := openScanChild(int(root.Fd()), "proc", true)
	if err == nil {
		unix.Close(fd)
	}
	if !errors.Is(err, unix.EXDEV) {
		t.Fatalf("opening procfs from root: %v", err)
	}
}
