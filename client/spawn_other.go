//go:build !windows && !ios && !android

package main

import (
	"os/exec"
	"syscall"
)

// startDetached starts exe with args in its own session, so it keeps running when this process
// exits (or crashes).
func startDetached(exe string, args ...string) error {
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// startWindow starts the app's window from the service's tray, in its own session.
func startWindow(exe string) error { return startDetached(exe) }
