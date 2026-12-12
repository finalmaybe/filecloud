//go:build !linux

package clientapp

import (
	"os"

	"github.com/mingming-cn/filecloud/internal/fscompat"
)

// A matching timestamp alone does not rule out a mapped write.
const verifyCachedBytes = true

func prepareScanVerification(*os.File) error { return nil }

func openScanChild(parent int, name string, directory bool) (int, error) {
	if directory {
		return openWorktreeDirectoryAt(parent, name)
	}
	return fscompat.Openat(parent, name, fscompat.O_RDONLY|fscompat.O_NOFOLLOW|fscompat.O_CLOEXEC|fscompat.O_NONBLOCK, 0)
}
