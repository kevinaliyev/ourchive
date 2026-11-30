//go:build !ios && !android

package main

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ourchive/ourchive/internal/agentcore"
	"github.com/ourchive/ourchive/internal/agentstatus"
	"github.com/ourchive/ourchive/internal/clientcore"
	"github.com/ourchive/ourchive/internal/ipc"
	"github.com/ourchive/ourchive/internal/procutil"
)

// isolate gives the test its own config folder and service socket.
func isolate(t *testing.T) (home, socket string) {
	t.Helper()
	home = shortDir(t)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("LOCALAPPDATA", home)
	t.Setenv("XDG_RUNTIME_DIR", home)
	return home, ipc.DefaultSocketPath()
}

// The window can't reach the app's own service, which holds the agent lock: it says so (not
// "the ourchive-agent service"), and "Try again" uses the service once it answers.
func TestServiceThatDoesntAnswerIsNamedAndRetried(t *testing.T) {
	_, socket := isolate(t)
	spawnService = func() error { return nil }
	t.Cleanup(func() { spawnService = func() error { return nil } })

	held, err := agentcore.AcquireInstanceLock(serviceLockOwner)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()

	c := startInProcess(localContributorFuncs())
	if c.stuck == nil {
		t.Fatalf("not treated as the app's own service: note %q", c.note)
	}
	stuck, ok := c.agent.(clientcore.StuckService)
	if !ok {
		t.Fatal("the agent doesn't offer a way out")
	}
	if p := stuck.ServiceProblem(); !strings.Contains(p, "background service") || strings.Contains(p, "ourchive-agent") {
		t.Fatalf("problem %q", p)
	}
	if c.enroll == nil || c.approveFolder == nil {
		t.Fatal("enrolling and approving should keep working for when sharing comes back")
	}
	if err := c.agent.AddHub("x.json"); err == nil {
		t.Fatal("adding a hub while stuck should explain why it can't")
	}

	// Nothing answers yet.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	err = stuck.RetryService(ctx)
	cancel()
	if err == nil || stuck.ServiceProblem() == "" {
		t.Fatalf("retry with nothing answering: %v", err)
	}

	engine := &fakeEngine{board: agentstatus.NewBoard()}
	engine.board.Update("https://hub.example", func(s *agentstatus.HubStatus) { s.State = agentstatus.StateConnected })
	stop := serveAs(t, socket, serviceName, engine, filepath.Join(filepath.Dir(socket), "hubs"), "")
	defer stop()
	if err := stuck.RetryService(context.Background()); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if p := stuck.ServiceProblem(); p != "" {
		t.Fatalf("still stuck after the service answered: %q", p)
	}
	waitFor(t, "the service's status", func() bool {
		s := c.agent.Status()
		return len(s) == 1 && s[0].HubURL == "https://hub.example"
	})
	if !c.agent.Retry("https://hub.example") {
		t.Fatal("retry didn't reach the service")
	}
	c.stop()

	// `ourchive-agent` holding the lock (a build from before the service socket) gets its own
	// message, and the way out is taking over from it (cliTakeover), not stopping a service.
	held.Release()
	cli, err := agentcore.AcquireInstanceLock(cliAgentOwner)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Release()
	if c := startInProcess(localContributorFuncs()); c.stuck == nil || c.stuck.ServiceProblem() != cliHeldProblem {
		t.Fatalf("ourchive-agent holder: stuck=%v note %q", c.stuck != nil, c.note)
	}
}

// TestHelperHoldsTheLock is the stand-in for an app service that doesn't answer: run as a child
// process by TestStopServiceTakesOverSharing, it holds the agent lock until it's ended.
func TestHelperHoldsTheLock(t *testing.T) {
	if os.Getenv("OURCHIVE_TEST_HOLD_LOCK") != "1" {
		t.Skip("helper process only")
	}
	l, err := agentcore.AcquireInstanceLock(serviceLockOwner)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	os.Stdout.WriteString("holding\n")
	time.Sleep(time.Minute)
}

// "Stop it": the window ends the service that holds the lock (after checking it's the same
// program), takes the lock and shares by itself.
func TestStopServiceTakesOverSharing(t *testing.T) {
	home, _ := isolate(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := procutil.Hide(exec.Command(exe, "-test.run=^TestHelperHoldsTheLock$"))
	cmd.Env = append(os.Environ(), "OURCHIVE_TEST_HOLD_LOCK=1", "HOME="+home, "USERPROFILE="+home)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	ready := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			if sc.Text() == "holding" {
				close(ready)
			}
		}
	}()
	select {
	case <-ready:
	case <-time.After(20 * time.Second):
		t.Fatal("the helper didn't take the lock")
	}
	if owner, pid := agentcore.LockHolder(); owner != serviceLockOwner || pid != cmd.Process.Pid {
		t.Fatalf("lock holder %q pid %d, want the helper (pid %d)", owner, pid, cmd.Process.Pid)
	}

	c := startInProcess(localContributorFuncs())
	if c.stuck == nil {
		t.Fatalf("not stuck: note %q", c.note)
	}
	if err := c.stuck.StopService(context.Background()); err != nil {
		t.Fatalf("stop: %v", err)
	}
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		t.Fatal("the service didn't exit")
	}
	if p := c.stuck.ServiceProblem(); p != "" {
		t.Fatalf("still stuck: %q", p)
	}
	if owner, pid := agentcore.LockHolder(); owner != windowLockOwner || pid != os.Getpid() {
		t.Fatalf("lock holder %q pid %d, want this window", owner, pid)
	}
	c.stop()
	if owner, _ := agentcore.LockHolder(); owner != "" {
		t.Fatalf("quitting left the lock with %q", owner)
	}
}

// endProcess refuses a pid that runs another program.
func TestEndProcessChecksTheProgram(t *testing.T) {
	var other *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		other = exec.Command("ping", "-n", "30", "127.0.0.1")
	case "linux":
		other = exec.Command("sleep", "30")
	default:
		t.Skip("the program can only be checked on Windows and Linux")
	}
	if err := procutil.Hide(other).Start(); err != nil {
		t.Skipf("can't start a stand-in program: %v", err)
	}
	t.Cleanup(func() { _ = other.Process.Kill(); _ = other.Wait() })
	if err := endProcess(other.Process.Pid); err == nil || !strings.Contains(err.Error(), strconv.Itoa(other.Process.Pid)) {
		t.Fatalf("ending another program: %v", err)
	}
}
