//go:build windows

package service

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
	oldKey, oldTask := runKeyPath, deleteOldTask
	runKeyPath = fmt.Sprintf(`Software\Ourchive\service-test-%d-%d`, os.Getpid(), time.Now().UnixNano())
	deleteOldTask = func() {}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKeyPath, registry.ALL_ACCESS)
	if err != nil {
		t.Skipf("no registry access: %v", err)
	}
	path := runKeyPath
	t.Cleanup(func() {
		k.Close()
		_ = registry.DeleteKey(registry.CURRENT_USER, path)
		runKeyPath, deleteOldTask = oldKey, oldTask
	})
	return k
}

// The app finds the entry `ourchive-agent service install` made, removes only that one, and
// treats "nothing to remove" as done.
func TestRegisteredAndUninstallTheAgentsLoginEntry(t *testing.T) {
	k := useTestRunKey(t)
	if on, err := Registered(); err != nil || on {
		t.Fatalf("Registered with no entry = %v, %v", on, err)
	}
	agent := `powershell.exe -NoProfile -WindowStyle Hidden -Command "& 'C:\Users\x\AppData\Local\Ourchive\ourchive-agent.exe' run"`
	if err := k.SetStringValue(taskName, agent); err != nil {
		t.Fatal(err)
	}
	if err := k.SetStringValue("Ourchive", `"C:\Apps\ourchive.exe" --service`); err != nil {
		t.Fatal(err)
	}
	if on, err := Registered(); err != nil || !on {
		t.Fatalf("Registered with the agent's entry = %v, %v", on, err)
	}

	if _, err := Uninstall(); err != nil {
		t.Fatal(err)
	}
	if on, _ := Registered(); on {
		t.Fatal("still registered after Uninstall")
	}
	if v, _, err := k.GetStringValue("Ourchive"); err != nil || v == "" {
		t.Fatalf("the app's own login item was removed too (%v)", err)
	}
	if _, err := Uninstall(); err != nil {
		t.Fatalf("Uninstall with nothing registered: %v", err)
	}
}
