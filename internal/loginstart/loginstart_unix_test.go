//go:build !windows && !darwin

package loginstart

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func useTestConfig(t *testing.T, haveSystemd bool) (dir string, calls *[]string) {
	t.Helper()
	dir = t.TempDir()
	oldHome, oldCtl := configHome, systemctl
	configHome = func() (string, error) { return dir, nil }
	var got []string
	systemctl = func(args ...string) error {
		if !haveSystemd {
			return errors.New("no systemd")
		}
		got = append(got, strings.Join(args, " "))
		if len(args) == 2 && args[0] == "enable" {
			wants := filepath.Join(dir, "systemd", "user", "default.target.wants")
			_ = os.MkdirAll(wants, 0o755)
			return os.WriteFile(filepath.Join(wants, args[1]), nil, 0o644)
		}
		return nil
	}
	t.Cleanup(func() { configHome, systemctl = oldHome, oldCtl })
	return dir, &got
}

var testEntry = Entry{
	Name: "Ourchive", Label: "com.ourchive.service", Unit: "ourchive", Description: "Ourchive background service",
	Exe: "/opt/Ourchive/ourchive", Args: []string{"--service"}, Legacy: []string{"--background"},
}

func TestSystemdUnitReplacesTheOldAutostartEntry(t *testing.T) {
	dir, calls := useTestConfig(t, true)
	auto := filepath.Join(dir, "autostart")
	_ = os.MkdirAll(auto, 0o755)
	old := filepath.Join(auto, "ourchive.desktop")
	if err := os.WriteFile(old, []byte("[Desktop Entry]\nExec=\"/opt/Ourchive/ourchive\" \"--background\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	migrated, err := MigrateLegacy(testEntry)
	if err != nil || !migrated {
		t.Fatalf("MigrateLegacy = %v, %v", migrated, err)
	}
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the old autostart entry is still there")
	}
	unit, err := os.ReadFile(filepath.Join(dir, "systemd", "user", "ourchive.service"))
	if err != nil || !strings.Contains(string(unit), `ExecStart="/opt/Ourchive/ourchive" "--service"`) || !strings.Contains(string(unit), "Restart=on-failure") {
		t.Fatalf("unit:\n%s (%v)", unit, err)
	}
	if on, _ := Enabled(testEntry); !on {
		t.Fatal("not enabled")
	}
	if strings.Join(*calls, ",") != "daemon-reload,enable ourchive.service" {
		t.Fatalf("systemctl calls: %v", *calls)
	}
	if err := Disable(testEntry); err != nil {
		t.Fatal(err)
	}
	if on, _ := Enabled(testEntry); on {
		t.Fatal("still enabled after Disable")
	}
	for _, c := range *calls {
		if strings.Contains(c, "--now") || strings.HasPrefix(c, "stop") {
			t.Fatalf("Disable stopped the running service: %v", *calls)
		}
	}
}

func TestAutostartWithoutSystemd(t *testing.T) {
	dir, _ := useTestConfig(t, false)
	if err := Enable(testEntry); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "autostart", "ourchive.desktop"))
	if err != nil || !strings.Contains(string(data), `Exec="/opt/Ourchive/ourchive" "--service"`) {
		t.Fatalf("autostart entry:\n%s (%v)", data, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "systemd", "user", "ourchive.service")); err == nil {
		t.Fatal("a unit was left without systemd")
	}
	if on, _ := Enabled(testEntry); !on {
		t.Fatal("not enabled")
	}
	if err := Disable(testEntry); err != nil {
		t.Fatal(err)
	}
	if on, _ := Enabled(testEntry); on {
		t.Fatal("still enabled")
	}
}
