package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func startServer(t *testing.T, s *Server) (string, context.CancelFunc) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s.sock")
	l, err := Listen(path)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = s.Serve(ctx, l); close(done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("Serve did not stop")
		}
	})
	return path, cancel
}

func TestCallsErrorsAndEvents(t *testing.T) {
	s := NewServer("test-service", "1.2.3")
	s.Handle("echo", func(_ context.Context, _ *Conn, p json.RawMessage) (any, error) {
		var in struct{ Text string }
		if err := json.Unmarshal(p, &in); err != nil {
			return nil, &Error{Code: CodeBadRequest, Message: err.Error()}
		}
		return map[string]string{"text": in.Text}, nil
	})
	s.Handle("fail", func(context.Context, *Conn, json.RawMessage) (any, error) {
		return nil, errors.New("boom")
	})
	s.Handle("subscribe", func(_ context.Context, c *Conn, _ json.RawMessage) (any, error) {
		go func() {
			for i := 1; i <= 3; i++ {
				_ = c.Send("tick", i)
			}
		}()
		return map[string]bool{"ok": true}, nil
	})
	path, _ := startServer(t, s)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := Dial(ctx, path)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer c.Close()

	var hello Hello
	if err := c.Call(ctx, "hello", nil, &hello); err != nil || hello.Protocol != ProtocolVersion || hello.Service != "test-service" || hello.Version != "1.2.3" || hello.PID != os.Getpid() {
		t.Fatalf("hello = %+v, %v", hello, err)
	}
	var out map[string]string
	if err := c.Call(ctx, "echo", map[string]string{"text": "hi"}, &out); err != nil || out["text"] != "hi" {
		t.Fatalf("echo = %v, %v", out, err)
	}
	var ie *Error
	if err := c.Call(ctx, "fail", nil, nil); !errors.As(err, &ie) || ie.Code != CodeFailed || ie.Message != "boom" {
		t.Fatalf("fail = %v", err)
	}
	if err := c.Call(ctx, "nope", nil, nil); !errors.As(err, &ie) || ie.Code != CodeUnknownMethod {
		t.Fatalf("unknown method = %v", err)
	}
	if err := c.Call(ctx, "subscribe", nil, nil); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	for want := 1; want <= 3; want++ {
		select {
		case ev := <-c.Events():
			var n int
			_ = json.Unmarshal(ev.Data, &n)
			if ev.Event != "tick" || n != want {
				t.Fatalf("event = %s %s, want tick %d", ev.Event, ev.Data, want)
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for events")
		}
	}
}

func TestUnsupportedVersionIsRefused(t *testing.T) {
	path, _ := startServer(t, NewServer("svc", "v"))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := Dial(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ch := make(chan frame, 1)
	c.mu.Lock()
	c.pending[42] = ch
	c.mu.Unlock()
	c.encMu.Lock()
	_ = c.enc.Encode(Request{V: 99, ID: 42, Method: "hello"})
	c.encMu.Unlock()
	select {
	case f := <-ch:
		if f.Error == nil || f.Error.Code != CodeUnsupportedVersion {
			t.Fatalf("got %+v, want unsupported_version", f)
		}
	case <-ctx.Done():
		t.Fatal("no answer")
	}
}

func TestListenRefusesALiveServiceAndReplacesAStaleSocket(t *testing.T) {
	path, cancel := startServer(t, NewServer("svc", "v"))
	if _, err := Listen(path); !errors.Is(err, ErrServiceRunning) {
		t.Fatalf("second Listen = %v, want ErrServiceRunning", err)
	}
	cancel()
	// Leave a socket file behind, as a crashed service would, and listen again.
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := Dial(context.Background(), path); err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("service still answering after stop")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil && !os.IsExist(err) {
		t.Logf("could not plant a stale file: %v", err)
	}
	l, err := Listen(path)
	if err != nil {
		t.Fatalf("Listen over a stale socket: %v", err)
	}
	_ = l.Close()
}

func TestDialWithoutServiceSaysSo(t *testing.T) {
	_, err := Dial(context.Background(), filepath.Join(t.TempDir(), "none.sock"))
	if !errors.Is(err, ErrNoService) {
		t.Fatalf("Dial = %v, want ErrNoService", err)
	}
}

func TestUpgradeHandsOverTheConnection(t *testing.T) {
	s := NewServer("test-service", "1")
	got := make(chan string, 1)
	s.HandleUpgrade("raw", func(_ context.Context, conn net.Conn) {
		buf := make([]byte, 5)
		if _, err := io.ReadFull(conn, buf); err != nil {
			got <- err.Error()
			return
		}
		got <- string(buf)
		_, _ = conn.Write([]byte("pong\n"))
	})
	path, _ := startServer(t, s)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, err := DialUpgrade(ctx, path, "raw")
	if err != nil {
		t.Fatalf("DialUpgrade: %v", err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("ping!")); err != nil {
		t.Fatal(err)
	}
	if v := <-got; v != "ping!" {
		t.Fatalf("handler read %q", v)
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || line != "pong\n" {
		t.Fatalf("reply %q %v", line, err)
	}

	var ie *Error
	if _, err := DialUpgrade(ctx, path, "nope"); !errors.As(err, &ie) || ie.Code != CodeUnknownMethod {
		t.Fatalf("unknown upgrade = %v", err)
	}
}

func TestOverlongMessageEndsTheConnection(t *testing.T) {
	path, _ := startServer(t, NewServer("test-service", "1"))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := Dial(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	huge := strings.Repeat("x", MaxMessage+10)
	if err := c.Call(ctx, "hello", map[string]string{"pad": huge}, nil); err == nil {
		t.Fatal("an overlong request must fail")
	}
}
