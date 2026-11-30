//go:build windows

package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/ourchive/ourchive/internal/procutil"
)

// A program named ourchive-agent… is found by name (old builds take no lock) and can be ended;
// another program can't be ended as ourchive-agent.
func TestCLIAgentFoundAndEndedByProgramName(t *testing.T) {
	ping := filepath.Join(os.Getenv("SystemRoot"), "System32", "PING.EXE")
	src, err := os.Open(ping)
	if err != nil {
		t.Skipf("no ping.exe to stand in: %v", err)
	}
	defer src.Close()
	stand := filepath.Join(t.TempDir(), "ourchive-agent-test.exe")
	dst, err := os.Create(stand)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		t.Fatal(err)
	}
	dst.Close()

	agent := procutil.Hide(exec.Command(stand, "-n", "60", "127.0.0.1"))
	if err := agent.Start(); err != nil {
		t.Skipf("can't start the stand-in: %v", err)
	}
	exited := make(chan struct{})
	go func() { _ = agent.Wait(); close(exited) }()
	t.Cleanup(func() { _ = agent.Process.Kill(); <-exited })

	if !containsPID(cliAgentPIDs(), agent.Process.Pid) {
		t.Fatalf("pid %d not found among %v", agent.Process.Pid, cliAgentPIDs())
	}

	other := procutil.Hide(exec.Command("ping", "-n", "60", "127.0.0.1"))
	if err := other.Start(); err != nil {
		t.Skipf("can't start ping: %v", err)
	}
	t.Cleanup(func() { _ = other.Process.Kill(); _ = other.Wait() })
	if containsPID(cliAgentPIDs(), other.Process.Pid) {
		t.Fatal("ping counted as ourchive-agent")
	}
	if err := endCLIAgent(other.Process.Pid); err == nil {
		t.Fatal("ended ping as if it were ourchive-agent")
	}

	if err := endCLIAgent(agent.Process.Pid); err != nil {
		t.Fatal(err)
	}
	<-exited
	if containsPID(cliAgentPIDs(), agent.Process.Pid) {
		t.Fatal("still listed after it was ended")
	}
}
