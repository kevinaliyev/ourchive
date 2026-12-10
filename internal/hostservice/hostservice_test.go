package hostservice

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ourchive/ourchive/internal/agentstatus"
	"github.com/ourchive/ourchive/internal/ipc"
)

type fakeEngine struct {
	board    *agentstatus.Board
	mu       sync.Mutex
	retried  []string
	retryAll int
	added    []string
	removed  []string
}

func (f *fakeEngine) Status() []agentstatus.HubStatus { return f.board.Snapshot() }
func (f *fakeEngine) Subscribe() (<-chan []agentstatus.HubStatus, func()) {
	return f.board.Subscribe()
}
func (f *fakeEngine) Retry(u string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.retried = append(f.retried, u)
	return u == "https://a.example"
}
func (f *fakeEngine) RetryAll() { f.mu.Lock(); f.retryAll++; f.mu.Unlock() }
func (f *fakeEngine) AddHub(p string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.added = append(f.added, p)
	return nil
}
func (f *fakeEngine) ForgetHub(u string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, u)
	f.board.Remove(u)
	return nil
}

func TestStatusRetryAndSubscribeOverIPC(t *testing.T) {
	e := &fakeEngine{board: agentstatus.NewBoard()}
	e.board.Update("https://a.example", func(h *agentstatus.HubStatus) { h.State = agentstatus.StateConnected })

	s := ipc.NewServer("test", "dev")
	Register(s, e)
	path := filepath.Join(t.TempDir(), "s.sock")
	l, err := ipc.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() { _ = s.Serve(ctx, l) }()

	c, err := ipc.Dial(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	var st []agentstatus.HubStatus
	if err := c.Call(ctx, "status", nil, &st); err != nil || len(st) != 1 || st[0].State != agentstatus.StateConnected {
		t.Fatalf("status = %+v, %v", st, err)
	}
	var ok map[string]bool
	if err := c.Call(ctx, "retry", map[string]string{"hub_url": "https://a.example"}, &ok); err != nil || !ok["ok"] {
		t.Fatalf("retry = %v, %v", ok, err)
	}
	if err := c.Call(ctx, "retry", nil, &ok); err != nil || !ok["ok"] || e.retryAll != 1 {
		t.Fatalf("retry all = %v, %v (retryAll=%d)", ok, err, e.retryAll)
	}

	if err := c.Call(ctx, "subscribe", nil, nil); err != nil {
		t.Fatal(err)
	}
	e.board.Update("https://a.example", func(h *agentstatus.HubStatus) { h.State = agentstatus.StateRetrying })
	for {
		select {
		case ev := <-c.Events():
			var snap []agentstatus.HubStatus
			_ = json.Unmarshal(ev.Data, &snap)
			if ev.Event == "status" && len(snap) == 1 && snap[0].State == agentstatus.StateRetrying {
				return
			}
		case <-ctx.Done():
			t.Fatal("no status event after a change")
		}
	}
}

func TestAddHubAndShutdown(t *testing.T) {
	e := &fakeEngine{board: agentstatus.NewBoard()}
	hubs := t.TempDir()
	stopped := make(chan struct{})
	s := ipc.NewServer("test", "dev")
	Register(s, e, Options{HubsDir: hubs, Shutdown: func() { close(stopped) }})
	path := filepath.Join(t.TempDir(), "s.sock")
	l, err := ipc.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() { _ = s.Serve(ctx, l) }()
	c, err := ipc.Dial(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	good := filepath.Join(hubs, "hub.json")
	for _, bad := range []string{filepath.Join(t.TempDir(), "x.json"), filepath.Join(hubs, "..", "x.json"), filepath.Join(hubs, "x.txt"), filepath.Join(hubs, "sub", "x.json"), hubs} {
		if err := c.Call(ctx, "add-hub", map[string]string{"config_path": bad}, nil); err == nil {
			t.Errorf("add-hub accepted %s", bad)
		}
	}
	if err := c.Call(ctx, "add-hub", map[string]string{"config_path": good}, nil); err != nil {
		t.Fatalf("add-hub: %v", err)
	}
	if len(e.added) != 1 || e.added[0] != good {
		t.Fatalf("added %v", e.added)
	}
	if err := c.Call(ctx, "shutdown", nil, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown didn't run")
	}

}
