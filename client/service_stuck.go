//go:build !ios && !android

package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"sync"
	"time"

	"github.com/ourchive/ourchive/internal/agentcore"
	"github.com/ourchive/ourchive/internal/agentstatus"
	"github.com/ourchive/ourchive/internal/clientcore"
)

// How the window and the app's own background service name themselves in the agent lock; they
// match startInProcess and runServiceMode.
const (
	windowLockOwner  = "Ourchive desktop app"
	serviceLockOwner = "Ourchive background service"
)

// stuckProblem is what Contribution says while the app's own background service holds this
// computer's sharing but doesn't answer the window.
const stuckProblem = "ourchive's background service is running but isn't answering this window, so this computer's " +
	"sharing can't be shown or changed here. Try again, or stop the service and share from this window instead."

// stuckService stands in for the agent while the app's own background service holds this
// computer's sharing (and the agent lock) but doesn't answer the window, for example when the
// window was started somewhere the service's socket can't be reached. It says so and offers two
// ways out (clientcore.StuckService): reach the service again, or stop it and share from this
// window. Once one works, everything goes to the agent that took over.
type stuckService struct {
	socket string
	// problem is shown until a way out works: stuckProblem, or cliHeldProblem while
	// `ourchive-agent` holds the lock without answering (cliTakeover is its way out).
	problem string
	board   *agentstatus.Board
	ctx     context.Context
	cancel  context.CancelFunc

	// wayOut runs one retry or stop at a time.
	wayOut sync.Mutex

	mu      sync.Mutex
	inner   *contributor // the agent that took over, once one did
	stopped bool
}

// stuckContributor is base (whose enroll, link and approve still work) with a stuckService as
// its agent, saying problem until a way out works.
func stuckContributor(base *contributor, socket, problem string) *contributor {
	ctx, cancel := context.WithCancel(context.Background())
	s := &stuckService{socket: socket, problem: problem, board: agentstatus.NewBoard(), ctx: ctx, cancel: cancel}
	base.agent, base.stuck = s, s
	return base
}

func (s *stuckService) current() *contributor {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inner
}

// ServiceProblem implements clientcore.StuckService.
func (s *stuckService) ServiceProblem() string {
	if s.current() != nil {
		return ""
	}
	return s.problem
}

func (s *stuckService) Status() []agentstatus.HubStatus { return s.board.Snapshot() }

func (s *stuckService) Subscribe() (<-chan []agentstatus.HubStatus, func()) {
	return s.board.Subscribe()
}

func (s *stuckService) Retry(hubURL string) bool {
	if in := s.current(); in != nil {
		return in.agent.Retry(hubURL)
	}
	return false
}

func (s *stuckService) RetryAll() {
	if in := s.current(); in != nil {
		in.retryAll()
	}
}

func (s *stuckService) AddHub(configPath string) error {
	if in := s.current(); in != nil {
		return in.agent.AddHub(configPath)
	}
	return errors.New("this computer's sharing isn't available while the background service doesn't answer: try again, or stop it first")
}

func (s *stuckService) ForgetHub(hubURL string) error {
	if in := s.current(); in != nil {
		return in.agent.ForgetHub(hubURL)
	}
	return errors.New("this computer's sharing isn't available while the background service doesn't answer: try again, or stop it first")
}

// RetryService implements clientcore.StuckService: connect to the service as the window does at
// start (starting it if it has gone in the meantime).
func (s *stuckService) RetryService(ctx context.Context) error {
	s.wayOut.Lock()
	defer s.wayOut.Unlock()
	if s.current() != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	client, hello, err := connectService(ctx, s.socket)
	if err != nil {
		return fmt.Errorf("the background service still isn't answering (%v)", err)
	}
	remote := newRemoteAgent(client, hello, s.socket)
	if !s.takeOver(&contributor{agent: remote, remote: remote}, remote.start) {
		remote.close(false)
		return errors.New("ourchive is quitting")
	}
	log.Printf("sharing runs in the background service (%s %s), which answers again", hello.Service, hello.Version)
	return nil
}

// StopService implements clientcore.StuckService: end the app's own service, which holds the
// agent lock, and run sharing in this window as when there is no service.
func (s *stuckService) StopService(ctx context.Context) error {
	s.wayOut.Lock()
	defer s.wayOut.Unlock()
	if s.current() != nil {
		return nil
	}
	lock, err := agentcore.AcquireInstanceLock(windowLockOwner)
	if errors.Is(err, agentcore.ErrAlreadyRunning) {
		// Read the holder now, not at start: it may have changed since.
		owner, pid := agentcore.LockHolder()
		if owner != serviceLockOwner || pid <= 0 {
			if owner == "" {
				owner = "another ourchive agent"
			}
			return fmt.Errorf("this computer's sharing is now held by %s, not the app's background service; stop that first", owner)
		}
		log.Printf("stopping the background service (pid %d), which doesn't answer this window", pid)
		if err := endProcess(pid); err != nil {
			return fmt.Errorf("couldn't stop the background service (pid %d): %w", pid, err)
		}
		lock, err = agentcore.AcquireInstanceLockWait(windowLockOwner, 10*time.Second)
	}
	if err != nil {
		return fmt.Errorf("couldn't take over this computer's sharing: %w", err)
	}
	agentcore.EnableUsageFile(filepath.Join(agentcore.ConfigDir(), "usage.json"))
	runner := agentcore.New(agentcore.Options{MaxRetries: 5})
	in := &contributor{agent: runner, runner: runner, lock: lock}
	if !s.takeOver(in, func() { in.run(context.Background()) }) {
		lock.Release()
		return errors.New("ourchive is quitting")
	}
	log.Print("sharing runs in this window now")
	return nil
}

// takeOver makes in the agent, starting it with start, unless the window is quitting.
func (s *stuckService) takeOver(in *contributor, start func()) bool {
	s.mu.Lock()
	if s.stopped || s.inner != nil {
		s.mu.Unlock()
		return false
	}
	start()
	s.inner = in
	s.mu.Unlock()
	go s.follow(in.agent)
	return true
}

// follow mirrors the agent that took over into the board the UI and tray watch.
func (s *stuckService) follow(a clientcore.Agent) {
	updates, unsubscribe := a.Subscribe()
	defer unsubscribe()
	for {
		select {
		case <-s.ctx.Done():
			return
		case _, ok := <-updates:
			if !ok {
				return
			}
			s.apply(a.Status())
		}
	}
}

func (s *stuckService) apply(snap []agentstatus.HubStatus) {
	seen := map[string]bool{}
	for _, h := range snap {
		h := h
		seen[h.HubURL] = true
		s.board.Update(h.HubURL, func(st *agentstatus.HubStatus) { *st = h })
	}
	for _, old := range s.board.Snapshot() {
		if !seen[old.HubURL] {
			s.board.Remove(old.HubURL)
		}
	}
}

// stop is the window quitting: whichever agent took over stops as it would have on its own.
func (s *stuckService) stop() {
	s.mu.Lock()
	s.stopped = true
	in := s.inner
	s.mu.Unlock()
	s.cancel()
	if in != nil {
		in.stop()
	}
}
