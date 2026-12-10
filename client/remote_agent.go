//go:build !ios && !android

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/ourchive/ourchive/internal/agentstatus"
	"github.com/ourchive/ourchive/internal/devicekeys"
	"github.com/ourchive/ourchive/internal/hubsession"
	"github.com/ourchive/ourchive/internal/ipc"
)

// remoteAgent is the window's connection to the background service. It implements
// clientcore.Agent over the local socket, and is the hubsession.Link the window's hub sessions
// use. Status comes from the service's live "status" events; when the service goes away it is
// started again, the subscription resumes and onConnect runs.
type remoteAgent struct {
	board  *agentstatus.Board
	socket string
	// onConnect runs after each reconnect (not the first connection, which the caller set up).
	onConnect func(context.Context)
	// onKeys runs when the app's own service reports that sessions or device keys changed.
	onKeys func(context.Context)
	// onQuit runs once when the app's own service says it is stopping on purpose (Quit in its
	// tray): the window exits too instead of starting it again. Set it with setOnQuit.
	onQuit   func()
	quitOnce sync.Once

	mu     sync.Mutex
	client *ipc.Client
	hello  ipc.Hello

	ctx     context.Context
	cancel  context.CancelFunc
	started sync.Once
	done    chan struct{}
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
	// The window is quitting: don't start a service it would leave behind.
	if ctx.Err() != nil {
		return nil, ipc.Hello{}, ctx.Err()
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
	return startDetached(exe, serviceFlag)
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

// newRemoteAgent wraps a connection made by connectService. Call start to follow it.
func newRemoteAgent(c *ipc.Client, hello ipc.Hello, socket string) *remoteAgent {
	ctx, cancel := context.WithCancel(context.Background())
	return &remoteAgent{board: agentstatus.NewBoard(), socket: socket, client: c, hello: hello, ctx: ctx, cancel: cancel, done: make(chan struct{})}
}

// start follows the service's status, reconnecting when it drops.
func (a *remoteAgent) start() { a.started.Do(func() { go a.loop() }) }

// ownService reports whether the app's own background service answers, rather than
// `ourchive-agent run`.
func (a *remoteAgent) ownService() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.hello.Service == serviceName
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
			if a.onConnect != nil {
				a.onConnect(a.ctx)
			}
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
	if a.onKeys != nil {
		if err := c.Call(a.ctx, devicekeys.MethodSubscribe, nil, nil); err != nil {
			log.Printf("background service: following device keys: %v", err)
		}
	}
	if a.ownService() {
		// Registers this connection for the service's "quit" event.
		_, _ = serviceTrayShown(a.ctx, c)
	}
	for {
		select {
		case <-a.ctx.Done():
			return
		case ev, ok := <-c.Events():
			if !ok {
				return
			}
			if ev.Event == devicekeys.EventKeys && a.onKeys != nil {
				go a.onKeys(a.ctx)
				continue
			}
			if ev.Event == eventQuit {
				a.quitting()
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

// serviceTrayShown asks the app's own service whether it shows the tray (service.info), which
// also signs this connection up for its "quit" event.
func serviceTrayShown(ctx context.Context, c *ipc.Client) (bool, error) {
	var info struct {
		Tray bool `json:"tray"`
	}
	if err := c.Call(ctx, methodServiceInfo, nil, &info); err != nil {
		return false, err
	}
	return info.Tray, nil
}

// setOnQuit sets what runs when the service quits on purpose.
func (a *remoteAgent) setOnQuit(fn func()) {
	a.mu.Lock()
	a.onQuit = fn
	a.mu.Unlock()
}

// quitting handles the service's "quit" event: stop following it (so the loop doesn't start it
// again) and let the window exit.
func (a *remoteAgent) quitting() {
	if a.ctx.Err() != nil {
		return // the window is already quitting
	}
	a.quitOnce.Do(func() {
		log.Print("the background service is quitting; closing the window too")
		a.mu.Lock()
		fn := a.onQuit
		a.mu.Unlock()
		a.cancel()
		if fn != nil {
			go fn()
		}
	})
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
	return a.Call(a.ctx, method, params, result)
}

// Call invokes a service method on the current connection, within 10 seconds.
func (a *remoteAgent) Call(ctx context.Context, method string, params, result any) error {
	a.mu.Lock()
	c := a.client
	a.mu.Unlock()
	if c == nil {
		return errors.New("the background service isn't connected yet; try again in a moment")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return c.Call(ctx, method, params, result)
}

// DialProxy opens a connection to the service's hub proxy (hubsession.Remote's transport).
func (a *remoteAgent) DialProxy(ctx context.Context) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return ipc.DialUpgrade(ctx, a.socket, hubsession.MethodProxy)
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

func (a *remoteAgent) ForgetHub(hubURL string) error {
	return a.call("remove-hub", map[string]string{"hub_url": hubURL}, nil)
}

// close ends the window's connection. With stopService, it first asks the app's own service to
// stop (the user quit); `ourchive-agent run` is never stopped from here.
func (a *remoteAgent) close(stopService bool) {
	// Stop the reconnect loop first, so it doesn't start the service again when it stops, and
	// wait for it: it closes its connection on the way out. If start was never called, mark the
	// loop as done so this doesn't wait for it.
	a.cancel()
	a.started.Do(func() { close(a.done) })
	<-a.done
	a.mu.Lock()
	c, ours := a.client, a.hello.Service == serviceName
	a.client = nil
	a.mu.Unlock()
	if c != nil {
		_ = c.Close()
	}
	if stopService && ours {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := stopOwnService(ctx, a.socket); err != nil {
			log.Printf("stopping the background service: %v", err)
		}
	}
}

// stopOwnService asks the app's own service on socket to stop, over a connection of its own.
// `ourchive-agent run`, or nothing at all, is left alone.
func stopOwnService(ctx context.Context, socket string) error {
	c, hello, err := dialService(ctx, socket)
	if err != nil {
		if errors.Is(err, ipc.ErrNoService) {
			return nil
		}
		return err
	}
	defer c.Close()
	if hello.Service != serviceName {
		return nil
	}
	return c.Call(ctx, "shutdown", nil, nil)
}
