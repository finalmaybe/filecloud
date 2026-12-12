//go:build linux

package clientapp

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

var _fsActionOpenat2 = unix.Openat2

func openActionParent(root *openedWorktree, relative string) (int, error) {
	fd, err := _fsActionOpenat2(int(root.directory.Fd()), relative, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
	if errors.Is(err, syscall.ENOSYS) {
		return openFSActionParentFallback(root, relative)
	}
	return fd, err
}

const verifyCachedBytes = false

// On ext4 repeated stores to a writable mmap can share one ctime while the
// page is dirty. Finish writeback before hashing so the next store must fault.
// We need clean pages, not a journal commit for each file in the worktree.
func prepareScanVerification(file *os.File) error {
	const flags = unix.SYNC_FILE_RANGE_WAIT_BEFORE | unix.SYNC_FILE_RANGE_WRITE | unix.SYNC_FILE_RANGE_WAIT_AFTER
	err := unix.SyncFileRange(int(file.Fd()), 0, 0, flags)
	if err == unix.ENOSYS || err == unix.EOPNOTSUPP || err == unix.EPERM {
		return file.Sync()
	}
	return err
}

// NO_XDEV also catches a bind mount of another directory on the same device.
func openScanChild(parent int, name string, directory bool) (int, error) {
	flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
	if directory {
		flags |= unix.O_DIRECTORY
	}
	fd, err := unix.Openat2(parent, name, &unix.OpenHow{Flags: uint64(flags), Resolve: unix.RESOLVE_NO_XDEV})
	if !errors.Is(err, unix.ENOSYS) {
		return fd, err
	}
	fd, err = unix.Openat(parent, name, flags, 0)
	if err != nil {
		return -1, err
	}
	mountID := func(fd int) (string, error) {
		b, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", fd))
		if err != nil {
			return "", err
		}
		for line := range strings.SplitSeq(string(b), "\n") {
			if id, ok := strings.CutPrefix(line, "mnt_id:"); ok {
				return strings.TrimSpace(id), nil
			}
		}
		return "", errors.New("could not identify scan mount")
	}
	a, err := mountID(parent)
	if err == nil {
		var b string
		b, err = mountID(fd)
		if err == nil && a != b {
			err = unix.EXDEV
		}
	}
	if err != nil {
		unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

func renameNoReplace(sourceParent int, source string, targetParent int, target string) error {
	return unix.Renameat2(sourceParent, source, targetParent, target, unix.RENAME_NOREPLACE)
}

func filesystemMtimeNS(value time.Time) int64 {
	return value.UnixNano()
}

func setFileMtime(file *os.File, value time.Time) error {
	timestamp := unix.NsecToTimespec(value.UnixNano())
	return unix.UtimesNanoAt(int(file.Fd()), "", []unix.Timespec{timestamp, timestamp}, unix.AT_EMPTY_PATH)
}
