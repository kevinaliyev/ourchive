//go:build !windows && !ios && !android

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// endProcess asks process pid to stop (the service stops cleanly on SIGTERM), but only if it runs
// a program of the same name as this one where that can be checked: the pid comes from the agent
// lock's owner file. The caller waits for the agent lock to come free.
func endProcess(pid int) error {
	if theirs, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)); err == nil {
		if exe, err := os.Executable(); err == nil && filepath.Base(theirs) != filepath.Base(exe) {
			return fmt.Errorf("process %d runs %s, not %s", pid, filepath.Base(theirs), filepath.Base(exe))
		}
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Signal(syscall.SIGTERM)
}
