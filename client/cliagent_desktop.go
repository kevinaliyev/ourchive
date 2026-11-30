//go:build !ios && !android

package main

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/ourchive/ourchive/internal/agentcore"
	"github.com/ourchive/ourchive/internal/clientcore"
	"github.com/ourchive/ourchive/internal/loginstart"
	"github.com/ourchive/ourchive/internal/service"
)

// cliAgentOwner is how `ourchive-agent run` names itself in the agent lock and on the service
// socket (cmd/agent), and how its program file name starts.
const cliAgentOwner = "ourchive-agent"

// cliHeldProblem is Contribution's reason while `ourchive-agent` holds this computer's sharing
// (the agent lock) without answering the window.
const cliHeldProblem = "ourchive-agent, the command-line agent, is sharing this computer, so the app can't show or change it here."

// cliTakeover lets the app take over from the command-line agent (clientcore.CLIAgent) on a
// computer where `ourchive-agent service install` set it to start at login before the app
// existed: its console window opens at every sign-in, and it shares the same machines as the
// app. Builds from before the agent lock (2026-11-27) even run beside the app's own service,
// and then the hub keeps dropping one connection for the other.
//
// Nothing happens until the person asks: the app only says what it found.
type cliTakeover struct {
	deps cliDeps
	// stuck is set while ourchive-agent holds the agent lock without answering the window:
	// taking over then starts the app's own service and hands sharing to it.
	stuck *stuckService
	// follows is set when the window follows ourchive-agent over the service socket. That works,
	// so taking over only moves the start at login, and ourchive-agent shares until sign-out.
	follows bool
	// retryAll reconnects the app's own sharing once an agent beside it has gone.
	retryAll func()

	busy sync.Mutex // one take-over at a time

	mu         sync.Mutex
	registered bool  // its login entry exists
	beside     []int // ourchive-agent processes running beside the app's own sharing
}

// cliDeps are the outside effects, replaced in tests.
type cliDeps struct {
	registered  func() (bool, error)
	uninstall   func() (string, error)
	enableLogin func() error
	running     func() []int
	holder      func() (string, int)
	end         func(pid int) error
	waitFree    func(time.Duration) error
}

func realCLIDeps() cliDeps {
	return cliDeps{
		registered: service.Registered,
		uninstall:  service.Uninstall,
		enableLogin: func() error {
			e, err := loginEntry()
			if err != nil {
				return err
			}
			return loginstart.Enable(e)
		},
		running: cliAgentPIDs,
		holder:  agentcore.LockHolder,
		end:     endCLIAgent,
		waitFree: func(d time.Duration) error {
			l, err := agentcore.AcquireInstanceLockWait(windowLockOwner, d)
			if err != nil {
				return err
			}
			l.Release()
			return nil
		},
	}
}

// newCLITakeover looks for ourchive-agent once, as the window starts. stuck is the stand-in
// agent when ourchive-agent holds the lock without answering; follows is set when the window
// follows it over the socket.
func newCLITakeover(deps cliDeps, stuck *stuckService, follows bool, retryAll func()) *cliTakeover {
	t := &cliTakeover{deps: deps, stuck: stuck, follows: follows, retryAll: retryAll}
	on, err := deps.registered()
	if err != nil {
		log.Printf("ourchive-agent's login entry: %v", err)
	}
	t.registered = on
	if !follows && stuck == nil {
		t.beside = deps.running()
	}
	if t.CLIAgentNote() != "" {
		log.Printf("ourchive-agent on this computer: starts at login %v, running beside the app %v, holding sharing %v", on, t.beside, stuck != nil)
	}
	return t
}

func (t *cliTakeover) held() bool { return t.stuck != nil && t.stuck.ServiceProblem() != "" }

// CLIAgentNote implements clientcore.CLIAgent.
func (t *cliTakeover) CLIAgentNote() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var what []string
	switch {
	case t.held():
		what = append(what, "is sharing this computer instead of the app")
	case len(t.beside) > 0:
		what = append(what, "is running beside the app and connects the same machines, so the hub keeps dropping one of the two connections")
	}
	if t.registered {
		what = append(what, "starts at every sign-in in a console window")
	}
	if len(what) == 0 {
		return ""
	}
	return "ourchive-agent, the command-line agent, " + strings.Join(what, ", and ") + "."
}

// TakeOverFromCLI implements clientcore.CLIAgent.
func (t *cliTakeover) TakeOverFromCLI(ctx context.Context) (string, error) {
	t.busy.Lock()
	defer t.busy.Unlock()
	t.mu.Lock()
	registered, beside := t.registered, append([]int(nil), t.beside...)
	t.mu.Unlock()
	held := t.held()

	var said []string
	if registered {
		if _, err := t.deps.uninstall(); err != nil {
			return "", fmt.Errorf("couldn't remove ourchive-agent's login entry: %w", err)
		}
		t.mu.Lock()
		t.registered = false
		t.mu.Unlock()
		log.Print("removed ourchive-agent's login entry")
		if err := t.deps.enableLogin(); err != nil {
			log.Printf("start at login: %v", err)
			said = append(said, "ourchive-agent no longer starts at sign-in, but turning on Start at login for ourchive didn't work ("+err.Error()+"). Turn it on in the tray.")
		} else {
			log.Print("start at login: on, in place of ourchive-agent")
			said = append(said, "ourchive starts at sign-in now, in place of ourchive-agent.")
		}
	}
	if t.follows {
		if registered {
			said = append(said, "ourchive-agent keeps sharing until you sign out; after that, ourchive does.")
		}
		return strings.Join(said, " "), nil
	}

	if held || len(beside) > 0 {
		pids := beside
		if owner, pid := t.deps.holder(); owner == cliAgentOwner && pid > 0 && !containsPID(pids, pid) {
			pids = append(pids, pid)
		}
		for _, pid := range pids {
			log.Printf("ending ourchive-agent (pid %d) so the app shares instead", pid)
			if err := t.deps.end(pid); err != nil {
				return "", fmt.Errorf("couldn't end ourchive-agent (pid %d): %w", pid, err)
			}
		}
		t.mu.Lock()
		t.beside = nil
		t.mu.Unlock()
		if held {
			if err := t.deps.waitFree(10 * time.Second); err != nil {
				return "", fmt.Errorf("ourchive-agent ended, but this computer's sharing didn't come free: %w", err)
			}
			if err := t.stuck.RetryService(ctx); err != nil {
				return "", err
			}
			said = append(said, "The app shares this computer now.")
		} else {
			if t.retryAll != nil {
				t.retryAll()
			}
			said = append(said, "ourchive-agent has stopped, and only the app shares this computer now.")
		}
	}
	return strings.Join(said, " "), nil
}

func containsPID(pids []int, pid int) bool {
	for _, p := range pids {
		if p == pid {
			return true
		}
	}
	return false
}

// cliAgent is the take-over offer for clientcore, or nil.
func (c *contributor) cliAgent() clientcore.CLIAgent {
	if c.cli == nil {
		return nil
	}
	return c.cli
}
