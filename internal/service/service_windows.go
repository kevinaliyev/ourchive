//go:build windows

package service

import (
	"errors"
	"fmt"

	"golang.org/x/sys/windows/registry"
)

// runKeyPath is the per-user Run key under HKEY_CURRENT_USER. Tests point it elsewhere.
var runKeyPath = `Software\Microsoft\Windows\CurrentVersion\Run`

// deleteOldTask removes the scheduled task much older versions registered, if there is one.
// Tests replace it.
var deleteOldTask = func() { hidden("schtasks", "/Delete", "/F", "/TN", taskName) }

func registered() (bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer k.Close()
	if _, _, err := k.GetStringValue(taskName); err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func uninstall() (string, error) {
	deleteOldTask()
	k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return fmt.Sprintf("There is no Windows startup entry %q", taskName), nil
	}
	if err != nil {
		return "", fmt.Errorf("remove Windows startup entry: %w", err)
	}
	defer k.Close()
	if err := k.DeleteValue(taskName); err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return fmt.Sprintf("There is no Windows startup entry %q", taskName), nil
		}
		return "", fmt.Errorf("remove Windows startup entry: %w", err)
	}
	return fmt.Sprintf("Removed Windows startup entry %q", taskName), nil
}
