//go:build linux || darwin

package clientapp

import (
	"os"
	"syscall"
)

func truncateTestSparseFile(path string, size int64) error { return os.Truncate(path, size) }

func testHasFIFO() bool                { return true }
func createTestFIFO(path string) error { return syscall.Mkfifo(path, 0o600) }
func isTestFIFO(info os.FileInfo) bool { return info.Mode()&os.ModeNamedPipe != 0 }
