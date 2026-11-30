package hubsession

import (
	"bytes"
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// syncBuffer collects log output from several goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func captureLog(t *testing.T) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	out, flags := log.Writer(), log.Flags()
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(out); log.SetFlags(flags) })
	return buf
}

// The app's webview calls the proxy outside an http.Server. A response it stops reading (a
// cancelled long-poll) is normal and logs nothing; other proxy messages still do.
func TestProxyStaysQuietWhenTheWebviewCancels(t *testing.T) {
	buf := captureLog(t)

	started := make(chan struct{})
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"partial":`)
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	}))
	defer hub.Close()

	store, err := Open(filepath.Join(t.TempDir(), "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	proxy := NewProxy(store, ProxyOptions{})
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/api/events/poll", nil).WithContext(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		proxy.Serve(httptest.NewRecorder(), req, hub.URL)
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the hub never answered")
	}
	time.Sleep(50 * time.Millisecond) // let the proxy start copying the body
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the proxy didn't return after the request was cancelled")
	}
	if got := buf.String(); strings.Contains(got, "copy error") || strings.Contains(got, "context canceled") {
		t.Fatalf("a cancelled request was logged: %q", got)
	}

	proxyErrorLog.Printf("httputil: ReverseProxy read error during body copy: %v", io.ErrUnexpectedEOF)
	if got := buf.String(); !strings.Contains(got, "hub proxy: httputil: ReverseProxy read error during body copy: unexpected EOF") {
		t.Fatalf("other proxy errors must still be logged, got %q", got)
	}
}
