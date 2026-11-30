//go:build windows

package loginstart

import (
	"fmt"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"
)

// useTestRunKey points the package at a scratch key under HKCU and removes it afterwards.
func useTestRunKey(t *testing.T) registry.Key {
	t.Helper()
	old := runKeyPath
	runKeyPath = fmt.Sprintf(`Software\Ourchive\loginstart-test-%d-%d`, os.Getpid(), time.Now().UnixNano())
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKeyPath, registry.ALL_ACCESS)
	if err != nil {
		t.Skipf("no registry access: %v", err)
	}
	path := runKeyPath
	t.Cleanup(func() {
		k.Close()
		_ = registry.DeleteKey(registry.CURRENT_USER, path)
		runKeyPath = old
	})
	return k
}

var testEntry = Entry{
	Name: "Ourchive", Label: "com.ourchive.service", Unit: "ourchive",
	Exe: `C:\Program Files\Ourchive\ourchive.exe`, Args: []string{"--service"}, Legacy: []string{"--background"},
}

func TestRunKeyEnableReplacesTheOldLoginItem(t *testing.T) {
	k := useTestRunKey(t)
	// The old login item (the window in the tray), under the name Wails gave it, plus an
	// unrelated program that must be left alone.
	if err := k.SetStringValue("ourchive", `"C:\Program Files\Ourchive\ourchive.exe" --background`); err != nil {
		t.Fatal(err)
	}
	if err := k.SetStringValue("Other", `"C:\Other\other.exe" --background`); err != nil {
		t.Fatal(err)
	}

	if on, _ := Enabled(testEntry); on {
		t.Fatal("the old item counts as the service's")
	}
	migrated, err := MigrateLegacy(testEntry)
	if err != nil || !migrated {
		t.Fatalf("MigrateLegacy = %v, %v", migrated, err)
	}
	v, _, err := k.GetStringValue("Ourchive")
	if err != nil || v != `"C:\Program Files\Ourchive\ourchive.exe" --service` {
		t.Fatalf("Run value = %q, %v", v, err)
	}
	if on, err := Enabled(testEntry); err != nil || !on {
		t.Fatalf("Enabled after migrating = %v, %v", on, err)
	}
	if again, _ := MigrateLegacy(testEntry); again {
		t.Fatal("migrated twice")
	}
	if v, _, _ := k.GetStringValue("Other"); v == "" {
		t.Fatal("another program's login item was removed")
	}

	if err := Disable(testEntry); err != nil {
		t.Fatal(err)
	}
	if on, _ := Enabled(testEntry); on {
		t.Fatal("still enabled after Disable")
	}
	names, _ := k.ReadValueNames(0)
	if len(names) != 1 || names[0] != "Other" {
		t.Fatalf("values left after Disable: %v", names)
	}
}

func TestRunKeyMigrateLeavesStartAtLoginOffWhenItWasOff(t *testing.T) {
	useTestRunKey(t)
	if migrated, err := MigrateLegacy(testEntry); err != nil || migrated {
		t.Fatalf("MigrateLegacy with no old item = %v, %v", migrated, err)
	}
	if on, _ := Enabled(testEntry); on {
		t.Fatal("migrating turned Start at login on")
	}
	if err := Enable(testEntry); err != nil {
		t.Fatal(err)
	}
	moved := testEntry
	moved.Exe = `D:\Portable\ourchive.exe`
	if on, _ := Enabled(moved); on {
		t.Fatal("an entry for another copy of the app counts as this one's")
	}
}
