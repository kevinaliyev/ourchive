//go:build !ios && !android

package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ourchive/ourchive/internal/agentstatus"
)

// fakeCLI records what a take-over did instead of touching the registry or processes.
type fakeCLI struct {
	mu           sync.Mutex
	registered   bool
	running      []int
	holderName   string
	holderPID    int
	uninstallErr error
	endErr       error
	uninstalled  int
	loginOn      int
	ended        []int
	retried      int
}

func (f *fakeCLI) deps() cliDeps {
	return cliDeps{
		registered: func() (bool, error) { f.mu.Lock(); defer f.mu.Unlock(); return f.registered, nil },
		uninstall: func() (string, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.uninstallErr != nil {
				return "", f.uninstallErr
			}
			f.uninstalled++
			f.registered = false
			return "removed", nil
		},
		enableLogin: func() error { f.mu.Lock(); defer f.mu.Unlock(); f.loginOn++; return nil },
		running:     func() []int { f.mu.Lock(); defer f.mu.Unlock(); return append([]int(nil), f.running...) },
		holder:      func() (string, int) { f.mu.Lock(); defer f.mu.Unlock(); return f.holderName, f.holderPID },
		end: func(pid int) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.endErr != nil {
				return f.endErr
			}
			f.ended = append(f.ended, pid)
			return nil
		},
		waitFree: func(time.Duration) error { return nil },
	}
}

func (f *fakeCLI) retryAll() { f.mu.Lock(); f.retried++; f.mu.Unlock() }

// The case on a computer set up with `ourchive-agent service install` before the app: an old agent
// starts at login and runs beside the app's own service. Taking over removes its login entry,
// turns on the app's start at login, ends the agent and reconnects the app's sharing.
func TestTakeOverFromAnAgentBesideTheApp(t *testing.T) {
	f := &fakeCLI{registered: true, running: []int{111, 222}}
	tk := newCLITakeover(f.deps(), nil, false, f.retryAll)
	note := tk.CLIAgentNote()
	if !strings.Contains(note, "beside the app") || !strings.Contains(note, "every sign-in") {
		t.Fatalf("note %q", note)
	}
	if f.uninstalled != 0 || len(f.ended) != 0 || f.loginOn != 0 {
		t.Fatal("finding ourchive-agent changed something before anyone asked")
	}

	msg, err := tk.TakeOverFromCLI(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if f.uninstalled != 1 || f.loginOn != 1 || len(f.ended) != 2 || f.ended[0] != 111 || f.ended[1] != 222 || f.retried != 1 {
		t.Fatalf("uninstalled %d, login on %d, ended %v, retried %d", f.uninstalled, f.loginOn, f.ended, f.retried)
	}
	if !strings.Contains(msg, "starts at sign-in now") || !strings.Contains(msg, "only the app shares") {
		t.Fatalf("message %q", msg)
	}
	if n := tk.CLIAgentNote(); n != "" {
		t.Fatalf("still offered after taking over: %q", n)
	}
}

// When the window follows a newer ourchive-agent over the socket, sharing works: taking over only
// moves the start at login and leaves the running agent alone until sign-out. One started by hand
// (no login entry) isn't offered at all.
func TestTakeOverFromAFollowedAgentMovesOnlyTheLoginEntry(t *testing.T) {
	f := &fakeCLI{registered: true, running: []int{333}, holderName: cliAgentOwner, holderPID: 333}
	tk := newCLITakeover(f.deps(), nil, true, f.retryAll)
	if n := tk.CLIAgentNote(); !strings.Contains(n, "every sign-in") || strings.Contains(n, "beside") {
		t.Fatalf("note %q", n)
	}
	msg, err := tk.TakeOverFromCLI(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if f.uninstalled != 1 || f.loginOn != 1 || len(f.ended) != 0 || f.retried != 0 {
		t.Fatalf("uninstalled %d, login on %d, ended %v, retried %d", f.uninstalled, f.loginOn, f.ended, f.retried)
	}
	if !strings.Contains(msg, "until you sign out") {
		t.Fatalf("message %q", msg)
	}

	byHand := newCLITakeover((&fakeCLI{running: []int{333}}).deps(), nil, true, nil)
	if n := byHand.CLIAgentNote(); n != "" {
		t.Fatalf("an ourchive-agent run by hand was offered: %q", n)
	}
}

// A take-over that fails says why and keeps offering what's left.
func TestTakeOverThatFailsKeepsTheOffer(t *testing.T) {
	f := &fakeCLI{registered: true, running: []int{444}, uninstallErr: errors.New("access denied")}
	tk := newCLITakeover(f.deps(), nil, false, f.retryAll)
	if _, err := tk.TakeOverFromCLI(context.Background()); err == nil || !strings.Contains(err.Error(), "login entry") {
		t.Fatalf("failed uninstall: %v", err)
	}
	if len(f.ended) != 0 || f.loginOn != 0 {
		t.Fatal("went on after the login entry couldn't be removed")
	}

	f.uninstallErr, f.endErr = nil, errors.New("not allowed")
	if _, err := tk.TakeOverFromCLI(context.Background()); err == nil || !strings.Contains(err.Error(), "444") {
		t.Fatalf("failed end: %v", err)
	}
	if n := tk.CLIAgentNote(); !strings.Contains(n, "beside the app") || strings.Contains(n, "sign-in") {
		t.Fatalf("after the login entry went but the agent didn't: %q", n)
	}
}

// ourchive-agent from before the service socket holds the agent lock: taking over ends it and
// hands sharing to the app's own service.
func TestTakeOverFromAnAgentHoldingSharing(t *testing.T) {
	_, socket := isolate(t)
	spawnService = func() error { return nil }
	t.Cleanup(func() { spawnService = func() error { return nil } })

	c := stuckContributor(localContributorFuncs(), socket, cliHeldProblem)
	f := &fakeCLI{holderName: cliAgentOwner, holderPID: 555}
	tk := newCLITakeover(f.deps(), c.stuck, false, c.retryAll)
	if n := tk.CLIAgentNote(); !strings.Contains(n, "instead of the app") {
		t.Fatalf("note %q", n)
	}

	engine := &fakeEngine{board: agentstatus.NewBoard()}
	engine.board.Update("https://hub.example", func(s *agentstatus.HubStatus) { s.State = agentstatus.StateConnected })
	stop := serveAs(t, socket, serviceName, engine, filepath.Join(filepath.Dir(socket), "hubs"), "")
	defer stop()

	msg, err := tk.TakeOverFromCLI(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(f.ended) != 1 || f.ended[0] != 555 || f.uninstalled != 0 || f.loginOn != 0 {
		t.Fatalf("ended %v, uninstalled %d, login on %d", f.ended, f.uninstalled, f.loginOn)
	}
	if !strings.Contains(msg, "The app shares this computer now") {
		t.Fatalf("message %q", msg)
	}
	if p := c.stuck.ServiceProblem(); p != "" || tk.CLIAgentNote() != "" {
		t.Fatalf("still held: problem %q, note %q", p, tk.CLIAgentNote())
	}
	waitFor(t, "the service's status", func() bool {
		s := c.agent.Status()
		return len(s) == 1 && s[0].HubURL == "https://hub.example"
	})
	c.stop()
}
