//go:build !linux

package clientapp

import "github.com/mingming-cn/filecloud/internal/fscompat"

func openScanChild(parent int, name string, directory bool) (int, error) {
	if directory {
		return openWorktreeDirectoryAt(parent, name)
	}
	return fscompat.Openat(parent, name, fscompat.O_RDONLY|fscompat.O_NOFOLLOW|fscompat.O_CLOEXEC|fscompat.O_NONBLOCK, 0)
}
