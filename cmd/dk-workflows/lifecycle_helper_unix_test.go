//go:build linux || darwin

package main

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// The helper can own gh/native descendants with inherited stdout/stderr. Kill
// its isolated process group on cancellation and cleanup, then WaitDelay bounds
// pipe draining even if a descendant changes its process group.
func isolateLifecycleHelper(child *exec.Cmd) func() {
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	kill := func() error {
		if child.Process == nil {
			return nil
		}
		err := syscall.Kill(-child.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	child.Cancel = kill
	return func() { _ = kill() }
}
