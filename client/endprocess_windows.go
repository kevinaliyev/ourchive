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
)

var queryFullProcessImageName = syscall.NewLazyDLL("kernel32.dll").NewProc("QueryFullProcessImageNameW")

// endProcess ends process pid and waits for it to exit, but only if it runs a program of the same
// name as this one: the pid comes from the agent lock's owner file.
func endProcess(pid int) error {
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
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if !strings.EqualFold(theirs, filepath.Base(exe)) {
		return fmt.Errorf("process %d runs %s, not %s", pid, theirs, filepath.Base(exe))
	}

	if err := syscall.TerminateProcess(h, 1); err != nil {
		return err
	}
	if ev, err := syscall.WaitForSingleObject(h, 10_000); err != nil || ev != syscall.WAIT_OBJECT_0 {
		return errors.New("it didn't exit")
	}
	return nil
}
