//go:build unix

package main

import (
	"os"
	"syscall"
)

// restartSelf replaces this process with the updated binary. The PID stays
// the same, so systemd keeps tracking the panel; the lock and listener were
// already released (both are close-on-exec).
func restartSelf() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return syscall.Exec(exe, os.Args, append(os.Environ(), "PANEL_RESTARTED=1"))
}
