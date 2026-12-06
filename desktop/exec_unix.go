//go:build !windows

package main

import (
	"os/exec"
	"syscall"
	"time"
)

func configureCLIProcess(cmd *exec.Cmd) {
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 3 * time.Second
}
