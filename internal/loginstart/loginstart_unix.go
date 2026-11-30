//go:build !windows && !darwin

package loginstart

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/ourchive/ourchive/internal/procutil"
	"github.com/ourchive/ourchive/internal/securestore"
)

// configHome is $XDG_CONFIG_HOME or ~/.config. Tests point it elsewhere.
var configHome = func() (string, error) {
	if d := os.Getenv("XDG_CONFIG_HOME"); filepath.IsAbs(d) {
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config"), nil
}

// systemctl runs `systemctl --user args…`. Tests replace it.
var systemctl = func(args ...string) error {
	path, err := exec.LookPath("systemctl")
	if err != nil {
		return err
	}
	return procutil.Hide(exec.Command(path, append([]string{"--user"}, args...)...)).Run()
}

func paths(e Entry) (unit, wants, desktop string, err error) {
	dir, err := configHome()
	if err != nil {
		return "", "", "", err
	}
	unit = filepath.Join(dir, "systemd", "user", e.Unit+".service")
	wants = filepath.Join(dir, "systemd", "user", "default.target.wants", e.Unit+".service")
	desktop = filepath.Join(dir, "autostart", e.Unit+".desktop")
	return unit, wants, desktop, nil
}

// quoteExec quotes one argument for systemd's ExecStart and an autostart Exec line, which share
// these rules for double-quoted words.
func quoteExec(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`", "$", `\$`)
	return `"` + r.Replace(s) + `"`
}

func execLine(e Entry) string {
	parts := []string{quoteExec(e.Exe)}
	for _, a := range e.Args {
		parts = append(parts, quoteExec(a))
	}
	return strings.Join(parts, " ")
}

// unitFile restarts the service after a crash but not after a clean exit (Quit).
func unitFile(e Entry) string {
	desc := e.Description
	if desc == "" {
		desc = e.Name
	}
	// A single % starts a systemd specifier.
	cmd := strings.ReplaceAll(execLine(e), "%", "%%")
	return `[Unit]
Description=` + desc + `

[Service]
ExecStart=` + cmd + `
Restart=on-failure
RestartSec=10

[Install]
WantedBy=default.target
`
}

func desktopFile(e Entry) string {
	return `[Desktop Entry]
Type=Application
Name=` + e.Name + `
Exec=` + execLine(e) + `
X-GNOME-Autostart-enabled=true
NoDisplay=true
Terminal=false
`
}

// legacyDesktops lists autostart entries that start e's program with a legacy argument.
func legacyDesktops(e Entry) ([]string, error) {
	_, _, own, err := paths(e)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(own)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".desktop") {
			continue
		}
		p := filepath.Join(dir, ent.Name())
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			if !strings.HasPrefix(line, "Exec=") || !strings.Contains(line, e.Exe) {
				continue
			}
			for _, l := range e.Legacy {
				if strings.Contains(line, " "+l) || strings.Contains(line, ` "`+l+`"`) {
					out = append(out, p)
				}
			}
		}
	}
	return out, nil
}

func enable(e Entry) error {
	unit, _, desktop, err := paths(e)
	if err != nil {
		return err
	}
	old, err := legacyDesktops(e)
	if err != nil {
		return err
	}
	for _, p := range old {
		_ = os.Remove(p)
	}
	if err := os.MkdirAll(filepath.Dir(unit), 0o755); err != nil {
		return err
	}
	if err := securestore.WriteFileAtomic(unit, []byte(unitFile(e))); err != nil {
		return err
	}
	_ = os.Chmod(unit, 0o644)
	// `enable` without --now: it starts at the next login; the service already runs.
	if err := systemctl("daemon-reload"); err == nil {
		if err := systemctl("enable", e.Unit+".service"); err == nil {
			_ = os.Remove(desktop)
			return nil
		}
	}
	// No systemd user instance: the desktop's autostart starts it instead.
	_ = os.Remove(unit)
	if err := os.MkdirAll(filepath.Dir(desktop), 0o755); err != nil {
		return err
	}
	return securestore.WriteFileAtomic(desktop, []byte(desktopFile(e)))
}

func disable(e Entry) error {
	unit, _, desktop, err := paths(e)
	if err != nil {
		return err
	}
	if _, err := os.Stat(unit); err == nil {
		// Without --now: disabling Start at login doesn't stop sharing.
		_ = systemctl("disable", e.Unit+".service")
		if err := os.Remove(unit); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		_ = systemctl("daemon-reload")
	}
	old, err := legacyDesktops(e)
	if err != nil {
		return err
	}
	for _, p := range append(old, desktop) {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func enabled(e Entry) (bool, error) {
	unit, wants, desktop, err := paths(e)
	if err != nil {
		return false, err
	}
	if data, err := os.ReadFile(unit); err == nil && string(data) == unitFile(e) {
		if _, err := os.Stat(wants); err == nil {
			return true, nil
		}
	}
	if data, err := os.ReadFile(desktop); err == nil && string(data) == desktopFile(e) {
		return true, nil
	}
	return false, nil
}

func hasLegacy(e Entry) (bool, error) {
	old, err := legacyDesktops(e)
	return len(old) > 0, err
}
