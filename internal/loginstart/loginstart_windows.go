//go:build windows

package loginstart

import (
	"errors"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// runKeyPath is the per-user Run key under HKEY_CURRENT_USER. Tests point it elsewhere.
var runKeyPath = `Software\Microsoft\Windows\CurrentVersion\Run`

func commandLine(e Entry) string {
	parts := []string{syscall.EscapeArg(e.Exe)}
	for _, a := range e.Args {
		parts = append(parts, syscall.EscapeArg(a))
	}
	return strings.Join(parts, " ")
}

func sameExe(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

func sameArgs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// runValue is one value of the Run key, split into program and arguments.
type runValue struct {
	name string
	exe  string
	args []string
}

func readRun(k registry.Key) ([]runValue, error) {
	names, err := k.ReadValueNames(0)
	if err != nil {
		return nil, err
	}
	var out []runValue
	for _, n := range names {
		v, _, err := k.GetStringValue(n)
		if err != nil {
			continue
		}
		parts, err := windows.DecomposeCommandLine(v)
		if err != nil || len(parts) == 0 {
			continue
		}
		out = append(out, runValue{name: n, exe: parts[0], args: parts[1:]})
	}
	return out, nil
}

// ours reports whether v starts e's program as e or as one of its legacy items.
func (e Entry) ours(v runValue) bool {
	return sameExe(v.exe, e.Exe) && (sameArgs(v.args, e.Args) || hasArg(v.args, e.Legacy))
}

func enable(e Entry) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKeyPath, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	vals, err := readRun(k)
	if err != nil {
		return err
	}
	for _, v := range vals {
		if !strings.EqualFold(v.name, e.Name) && e.ours(v) {
			_ = k.DeleteValue(v.name)
		}
	}
	return k.SetStringValue(e.Name, commandLine(e))
}

func disable(e Entry) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.QUERY_VALUE|registry.SET_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer k.Close()
	vals, err := readRun(k)
	if err != nil {
		return err
	}
	for _, v := range vals {
		if e.ours(v) {
			if err := k.DeleteValue(v.name); err != nil && !errors.Is(err, registry.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

func enabled(e Entry) (bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer k.Close()
	vals, err := readRun(k)
	if err != nil {
		return false, err
	}
	for _, v := range vals {
		if strings.EqualFold(v.name, e.Name) && sameExe(v.exe, e.Exe) && sameArgs(v.args, e.Args) {
			return true, nil
		}
	}
	return false, nil
}

func hasLegacy(e Entry) (bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer k.Close()
	vals, err := readRun(k)
	if err != nil {
		return false, err
	}
	for _, v := range vals {
		if sameExe(v.exe, e.Exe) && hasArg(v.args, e.Legacy) {
			return true, nil
		}
	}
	return false, nil
}
