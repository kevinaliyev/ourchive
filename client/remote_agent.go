//go:build !ios && !android

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/ourchive/ourchive/internal/agentstatus"
	"github.com/ourchive/ourchive/internal/ipc"
)

// remoteAgent is the window's view of the background service: it implements clientcore.Agent
// over the local socket. Status comes from the service's live "status" events; when the service
// goes away it is started again and the subscription resumes.
type remoteAgent struct {
	board  *agentstatus.Board
	socket string

	mu     sync.Mutex
	client *ipc.Client
	hello  ipc.Hello

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
}

// connectService returns a connection to the background service, starting it (or replacing an
// older version of it) when needed.
func connectService(ctx context.Context, socket string) (*ipc.Client, ipc.Hello, error) {
	c, hello, err := dialService(ctx, socket)
	if err == nil && hello.Service == serviceName && !sameVersion(hello.Version, version) {
		// The app was updated while its old service kept running: replace it.
		log.Printf("service %s is running; this app is %s, so restarting it", hello.Version, version)
		_ = c.Call(ctx, "shutdown", nil, nil)
		_ = c.Close()
		waitGone(ctx, socket, 10*time.Second)
		c, err = nil, errors.New("replaced")
	}
	if err == nil {
		return c, hello, nil
	}
	if serr := spawnService(); serr != nil {
		return nil, ipc.Hello{}, fmt.Errorf("start the background service: %w", serr)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if c, hello, err := dialService(ctx, socket); err == nil {
			return c, hello, nil
		}
		select {
		case <-ctx.Done():
			return nil, ipc.Hello{}, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return nil, ipc.Hello{}, errors.New("the background service didn't start; see service.log")
}

// spawnService starts this executable as the background service. Tests replace it.
var spawnService = func() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return startDetached(exe, "--service")
}

func dialService(ctx context.Context, socket string) (*ipc.Client, ipc.Hello, error) {
	dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	c, err := ipc.Dial(dctx, socket)
	if err != nil {
		return nil, ipc.Hello{}, err
	}
	var hello ipc.Hello
	if err := c.Call(dctx, "hello", nil, &hello); err != nil {
		_ = c.Close()
		return nil, ipc.Hello{}, err
	}
	return c, hello, nil
}

func waitGone(ctx context.Context, socket string, max time.Duration) {
	deadline := time.Now().Add(max)
	for time.Now().Before(deadline) {
		c, _, err := dialService(ctx, socket)
		if err != nil {
			return
		}
		_ = c.Close()
		time.Sleep(200 * time.Millisecond)
	}
}

func sameVersion(a, b string) bool {
	return strings.TrimPrefix(strings.TrimSpace(a), "v") == strings.TrimPrefix(strings.TrimSpace(b), "v")
}

func newRemoteAgent(c *ipc.Client, hello ipc.Hello, socket string) *remoteAgent {
	ctx, cancel := context.WithCancel(context.Background())
	a := &remoteAgent{board: agentstatus.NewBoard(), socket: socket, client: c, hello: hello, ctx: ctx, cancel: cancel, done: make(chan struct{})}
	go a.loop()
	return a
}

// loop keeps one subscription alive, reconnecting (and restarting the service) when it drops.
func (a *remoteAgent) loop() {
	defer close(a.done)
	backoff := time.Second
	for a.ctx.Err() == nil {
		a.mu.Lock()
		c := a.client
		a.mu.Unlock()
		if c == nil {
			nc, hello, err := connectService(a.ctx, a.socket)
			if err != nil {
				log.Printf("background service: %v (retrying in %s)", err, backoff)
				select {
				case <-a.ctx.Done():
					return
				case <-time.After(backoff):
				}
				if backoff < 30*time.Second {
					backoff *= 2
				}
				continue
			}
			a.mu.Lock()
			a.client, a.hello, c = nc, hello, nc
			a.mu.Unlock()
			log.Printf("connected to the background service (%s %s, pid %d)", hello.Service, hello.Version, hello.PID)
		}
		backoff = time.Second
		a.follow(c)
		_ = c.Close()
		a.mu.Lock()
		if a.client == c {
			a.client = nil
		}
		a.mu.Unlock()
	}
}

// follow subscribes and applies status events until the connection ends.
func (a *remoteAgent) follow(c *ipc.Client) {
	var snap []agentstatus.HubStatus
	if err := c.Call(a.ctx, "status", nil, &snap); err == nil {
		a.apply(snap)
	}
	if err := c.Call(a.ctx, "subscribe", nil, nil); err != nil {
		return
	}
	for {
		select {
		case <-a.ctx.Done():
			return
		case ev, ok := <-c.Events():
			if !ok {
				return
			}
			if ev.Event != "status" {
				continue
			}
			var s []agentstatus.HubStatus
			if json.Unmarshal(ev.Data, &s) == nil {
				a.apply(s)
			}
		}
	}
}

// apply mirrors a service snapshot into the local board the UI subscribes to.
func (a *remoteAgent) apply(snap []agentstatus.HubStatus) {
	seen := map[string]bool{}
	for _, h := range snap {
		h := h
		seen[h.HubURL] = true
		a.board.Update(h.HubURL, func(s *agentstatus.HubStatus) { *s = h })
	}
	for _, old := range a.board.Snapshot() {
		if !seen[old.HubURL] {
			a.board.Remove(old.HubURL)
		}
	}
}

func (a *remoteAgent) call(method string, params, result any) error {
	a.mu.Lock()
	c := a.client
	a.mu.Unlock()
	if c == nil {
		return errors.New("the background service isn't connected yet; try again in a moment")
	}
	ctx, cancel := context.WithTimeout(a.ctx, 10*time.Second)
	defer cancel()
	return c.Call(ctx, method, params, result)
}

func (a *remoteAgent) Status() []agentstatus.HubStatus { return a.board.Snapshot() }

func (a *remoteAgent) Subscribe() (<-chan []agentstatus.HubStatus, func()) {
	return a.board.Subscribe()
}

func (a *remoteAgent) Retry(hubURL string) bool {
	var res map[string]bool
	if err := a.call("retry", map[string]string{"hub_url": hubURL}, &res); err != nil {
		log.Printf("retry %s: %v", hubURL, err)
		return false
	}
	return res["ok"]
}

func (a *remoteAgent) RetryAll() { _ = a.call("retry", map[string]string{}, nil) }

func (a *remoteAgent) AddHub(configPath string) error {
	return a.call("add-hub", map[string]string{"config_path": configPath}, nil)
}

// close ends the window's connection. With stopService, it first asks the app's own service to
// stop (the user quit); `ourchive-agent run` is never stopped from here.
func (a *remoteAgent) close(stopService bool) {
	// Stop the reconnect loop first, so it doesn't start the service again when it stops.
	a.cancel()
	a.mu.Lock()
	c, ours := a.client, a.hello.Service == serviceName
	a.mu.Unlock()
	if c != nil {
		if stopService && ours {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if err := c.Call(ctx, "shutdown", nil, nil); err != nil {
				log.Printf("stopping the background service: %v", err)
			}
			cancel()
		}
		_ = c.Close()
	}
	<-a.done
}
