//go:build !windows && !ios && !android

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/ourchive/ourchive/internal/agentcore"
)

// endProcess asks process pid to stop (the service stops cleanly on SIGTERM), but only if it runs
// a program of the same name as this one where that can be checked: the pid comes from the agent
// lock's owner file. The caller waits for the agent lock to come free.
func endProcess(pid int) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	mine := filepath.Base(exe)
	return endProcessIf(pid, mine, func(theirs string) bool { return theirs == mine })
}

// endCLIAgent asks `ourchive-agent` process pid to stop, but only if its program is still named
// ourchive-agent… where that can be checked.
func endCLIAgent(pid int) error {
	return endProcessIf(pid, cliAgentOwner, isCLIAgentProgram)
}

func isCLIAgentProgram(base string) bool {
	return strings.HasPrefix(strings.ToLower(base), cliAgentOwner)
}

func endProcessIf(pid int, want string, match func(base string) bool) error {
	if theirs, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)); err == nil && !match(filepath.Base(theirs)) {
		return fmt.Errorf("process %d runs %s, not %s", pid, filepath.Base(theirs), want)
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Signal(syscall.SIGTERM)
}

// cliAgentPIDs is the `ourchive-agent` holding the agent lock, if one does. Elsewhere it starts
// at login through launchd or systemd, which stop it when its entry is removed (service.Uninstall).
func cliAgentPIDs() []int {
	if owner, pid := agentcore.LockHolder(); owner == cliAgentOwner && pid > 0 && pid != os.Getpid() {
		return []int{pid}
	}
	return nil
}
