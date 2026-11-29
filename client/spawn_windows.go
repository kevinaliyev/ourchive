//go:build windows

package main

import (
	"os/exec"
	"syscall"
)

const (
	createNoWindow         = 0x08000000
	createNewProcessGroup  = 0x00000200
	createBreakawayFromJob = 0x01000000
)

// startDetached starts exe with args as a windowless process of its own, so it keeps running when
// this process exits (or crashes). Breaking away from a job object is tried first; some launchers
// don't allow it, and then it starts without.
func startDetached(exe string, args ...string) error {
	for _, flags := range []uint32{createNoWindow | createNewProcessGroup | createBreakawayFromJob, createNoWindow | createNewProcessGroup} {
		cmd := exec.Command(exe, args...)
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: flags}
		if err := cmd.Start(); err == nil {
			return cmd.Process.Release()
		} else if flags&createBreakawayFromJob == 0 {
			return err
		}
	}
	return nil
}
