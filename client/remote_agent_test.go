//go:build !ios && !android

package main

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ourchive/ourchive/internal/agentstatus"
	"github.com/ourchive/ourchive/internal/hostservice"
	"github.com/ourchive/ourchive/internal/ipc"
)

type fakeEngine struct {
	board *agentstatus.Board
	mu    sync.Mutex
	added []string
	retry []string
}

func (f *fakeEngine) Status() []agentstatus.HubStatus { return f.board.Snapshot() }
func (f *fakeEngine) Subscribe() (<-chan []agentstatus.HubStatus, func()) {
	return f.board.Subscribe()
}
func (f *fakeEngine) Retry(u string) bool {
	f.mu.Lock()
	f.retry = append(f.retry, u)
	f.mu.Unlock()
	return true
}
func (f *fakeEngine) RetryAll() {}
func (f *fakeEngine) AddHub(p string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.added = append(f.added, p)
	return nil
}

// serve runs a stand-in service on socket until the returned stop is called.
func serve(t *testing.T, socket string, e *fakeEngine, hubs string) func() {
	t.Helper()
	l, err := ipc.Listen(socket)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := ipc.NewServer("stand-in", "test")
	hostservice.Register(s, e, hostservice.Options{HubsDir: hubs})
	done := make(chan struct{})
	go func() { _ = s.Serve(ctx, l); close(done) }()
	return func() { cancel(); <-done }
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRemoteAgentFollowsTheService(t *testing.T) {
	dir := t.TempDir()
	socket := filepath.Join(dir, "s.sock")
	hubs := filepath.Join(dir, "hubs")
	e := &fakeEngine{board: agentstatus.NewBoard()}
	e.board.Update("https://a.example", func(h *agentstatus.HubStatus) { h.State = agentstatus.StateConnected })
	stop := serve(t, socket, e, hubs)

	spawned := 0
	spawnService = func() error { spawned++; return nil }
	t.Cleanup(func() { spawnService = func() error { return nil } })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, hello, err := connectService(ctx, socket)
	if err != nil || hello.Service != "stand-in" || spawned != 0 {
		t.Fatalf("connectService: %v %+v spawned=%d", err, hello, spawned)
	}
	a := newRemoteAgent(c, hello, socket)
	defer a.close(false)

	waitFor(t, "the first status", func() bool {
		st := a.Status()
		return len(st) == 1 && st[0].State == agentstatus.StateConnected
	})
	e.board.Update("https://b.example", func(h *agentstatus.HubStatus) { h.State = agentstatus.StateRetrying })
	waitFor(t, "a live update", func() bool { return len(a.Status()) == 2 })
	e.board.Remove("https://a.example")
	waitFor(t, "a removed hub", func() bool { return len(a.Status()) == 1 })

	if err := a.AddHub(filepath.Join(hubs, "c.json")); err != nil {
		t.Fatalf("AddHub: %v", err)
	}
	if !a.Retry("https://b.example") {
		t.Fatal("Retry")
	}

	// The service goes away and comes back: the window reconnects and catches up.
	stop()
	e.board.Update("https://d.example", func(h *agentstatus.HubStatus) { h.State = agentstatus.StateConnected })
	stop = serve(t, socket, e, hubs)
	defer stop()
	waitFor(t, "a reconnect", func() bool { return len(a.Status()) == 2 })
	if spawned == 0 {
		t.Fatal("a vanished service wasn't restarted")
	}
}
