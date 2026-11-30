// Package service registers the command-line agent (`ourchive-agent run`) to start when the user
// logs in, per user and without admin rights: `ourchive-agent service install` and `uninstall`.
//
// The desktop app reads it too. On a computer where `ourchive-agent` was installed this way
// before the app, the app offers to take over (Registered, then Uninstall), so the agent's
// console window stops opening at login and the app's background service shares instead.
package service

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/ourchive/ourchive/internal/procutil"
)

const (
	taskName      = "OurchiveAgent"
	winRunRegPath = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`
	darwinLabel   = "com.ourchive.agent"
	linuxUnit     = "ourchive-agent.service"
)

// Install registers the agent binary to start silently on user login (no admin/UAC required).
func Install(exePath string) (string, error) {
	absExe, err := filepath.Abs(exePath)
	if err != nil {
		return "", err
	}

	switch runtime.GOOS {
	case "windows":
		// User-level HKCU Run entry (no admin/UAC required; visible in Task Manager -> Startup apps).
		val := fmt.Sprintf(`powershell.exe -NoProfile -WindowStyle Hidden -Command "& '%s' run"`, strings.ReplaceAll(absExe, `'`, `''`))
		cmd := exec.Command("reg", "add", winRunRegPath, "/v", taskName, "/t", "REG_SZ", "/d", val, "/f")
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("register Windows startup entry: %w (%s)", err, strings.TrimSpace(string(out)))
		}
		return fmt.Sprintf("Installed Windows user startup entry %q -> %s", taskName, absExe), nil

	case "darwin":
		plistPath, err := darwinPlistPath()
		if err != nil {
			return "", err
		}
		if err := os.MkdirAll(filepath.Dir(plistPath), 0o755); err != nil {
			return "", err
		}
		plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>run</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
</dict>
</plist>
`, darwinLabel, absExe)
		if err := os.WriteFile(plistPath, []byte(plist), 0o644); err != nil {
			return "", err
		}
		_ = exec.Command("launchctl", "unload", plistPath).Run()
		_ = exec.Command("launchctl", "load", plistPath).Run()
		return fmt.Sprintf("Installed macOS LaunchAgent at %s", plistPath), nil

	default: // linux
		unitPath, err := linuxUnitPath()
		if err != nil {
			return "", err
		}
		if err := os.MkdirAll(filepath.Dir(unitPath), 0o755); err != nil {
			return "", err
		}
		unit := fmt.Sprintf(`[Unit]
Description=ourchive share & compute agent
After=network-online.target

[Service]
ExecStart=%s run
Restart=always
RestartSec=5

[Install]
WantedBy=default.target
`, absExe)
		if err := os.WriteFile(unitPath, []byte(unit), 0o644); err != nil {
			return "", err
		}
		_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
		_ = exec.Command("systemctl", "--user", "enable", "--now", linuxUnit).Run()
		return fmt.Sprintf("Installed systemd user service at %s", unitPath), nil
	}
}

// Uninstall removes the user-level auto-start registration. It starts no console window, so the
// desktop app can call it too. Nothing registered is not an error.
func Uninstall() (string, error) { return uninstall() }

// Registered reports whether `ourchive-agent run` is registered to start at login for this user.
func Registered() (bool, error) { return registered() }

func darwinPlistPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", darwinLabel+".plist"), nil
}

func linuxUnitPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "systemd", "user", linuxUnit), nil
}

// hidden runs a helper command without a console window and ignores its result.
func hidden(name string, args ...string) {
	_ = procutil.Hide(exec.Command(name, args...)).Run()
}
