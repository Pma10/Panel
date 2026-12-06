//go:build windows

package main

import (
	"os"
	"os/exec"
	"syscall"
)

// restartSelf starts the updated binary as a new process with the same
// arguments and output, then this one exits. The new process waits for the
// data lock and port to be released (PANEL_RESTARTED).
func restartSelf() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, os.Args[1:]...)
	cmd.Env = append(os.Environ(), "PANEL_RESTARTED=1")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNewProcessGroup}
	return cmd.Start()
}
