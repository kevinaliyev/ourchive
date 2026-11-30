//go:build !windows

package service

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"runtime"
)

// entryPath is the LaunchAgent (macOS) or systemd user unit (elsewhere) that Install writes.
func entryPath() (string, error) {
	if runtime.GOOS == "darwin" {
		return darwinPlistPath()
	}
	return linuxUnitPath()
}

func registered() (bool, error) {
	path, err := entryPath()
	if err != nil {
		return false, err
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func uninstall() (string, error) {
	path, err := entryPath()
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "darwin" {
		hidden("launchctl", "unload", path)
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		return fmt.Sprintf("Removed macOS LaunchAgent %s", path), nil
	}
	hidden("systemctl", "--user", "disable", "--now", linuxUnit)
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	hidden("systemctl", "--user", "daemon-reload")
	return fmt.Sprintf("Removed systemd user service %s", path), nil
}
