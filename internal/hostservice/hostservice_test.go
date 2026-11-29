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
