//go:build windows

package clientapp

import (
	"os"

	"golang.org/x/sys/windows"
)

func truncateTestSparseFile(path string, size int64) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	// NTFS requires explicit sparse allocation before extending past the volume size.
	var returned uint32
	if err := windows.DeviceIoControl(windows.Handle(f.Fd()), windows.FSCTL_SET_SPARSE, nil, 0, nil, 0, &returned, nil); err != nil {
		return err
	}
	return f.Truncate(size)
}

// Windows has no filesystem FIFO. A reparse point exercises the identical
// scanner and checkout rejection boundary without requiring developer-mode
// named-pipe privileges.
func testHasFIFO() bool                { return false }
func createTestFIFO(path string) error { return createTestSymlink("missing", path) }
func isTestFIFO(info os.FileInfo) bool { return isTestReparse(info) }
