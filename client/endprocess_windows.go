//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var queryFullProcessImageName = syscall.NewLazyDLL("kernel32.dll").NewProc("QueryFullProcessImageNameW")

// endProcess ends process pid and waits for it to exit, but only if it runs a program of the same
// name as this one: the pid comes from the agent lock's owner file.
func endProcess(pid int) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	mine := filepath.Base(exe)
	return endProcessIf(pid, mine, func(theirs string) bool { return strings.EqualFold(theirs, mine) })
}

// endCLIAgent ends `ourchive-agent` process pid and waits for it to exit, but only if its program
// is still named ourchive-agent…: the pid may have been reused since it was found.
func endCLIAgent(pid int) error {
	return endProcessIf(pid, cliAgentOwner, isCLIAgentProgram)
}

// isCLIAgentProgram reports whether a program's file name is the command-line agent's, as the
// install command saves it (ourchive-agent.exe) or as it's downloaded
// (ourchive-agent-windows-amd64.exe).
func isCLIAgentProgram(base string) bool {
	return strings.HasPrefix(strings.ToLower(base), cliAgentOwner)
}

func endProcessIf(pid int, want string, match func(base string) bool) error {
	const processQueryLimitedInformation = 0x1000
	h, err := syscall.OpenProcess(syscall.PROCESS_TERMINATE|syscall.SYNCHRONIZE|processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(h)

	buf := make([]uint16, syscall.MAX_LONG_PATH)
	n := uint32(len(buf))
	if r, _, err := queryFullProcessImageName.Call(uintptr(h), 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n))); r == 0 {
		return fmt.Errorf("can't tell which program it runs: %w", err)
	}
	theirs := filepath.Base(syscall.UTF16ToString(buf[:n]))
	if !match(theirs) {
		return fmt.Errorf("process %d runs %s, not %s", pid, theirs, want)
	}

	if err := syscall.TerminateProcess(h, 1); err != nil {
		return err
	}
	if ev, err := syscall.WaitForSingleObject(h, 10_000); err != nil || ev != syscall.WAIT_OBJECT_0 {
		return errors.New("it didn't exit")
	}
	return nil
}

// cliAgentPIDs lists the running `ourchive-agent` processes of any kind. Builds from before the
// agent lock (2026-11-27) don't take it, so they're found by program name, not by the lock.
func cliAgentPIDs() []int {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snap)
	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	var pids []int
	self := uint32(os.Getpid())
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		if e.ProcessID != self && isCLIAgentProgram(windows.UTF16ToString(e.ExeFile[:])) {
			pids = append(pids, int(e.ProcessID))
		}
	}
	return pids
}
