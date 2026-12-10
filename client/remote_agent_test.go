//go:build !ios && !android

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ourchive/ourchive/internal/agentstatus"
	"github.com/ourchive/ourchive/internal/devicekeys"
	"github.com/ourchive/ourchive/internal/hostservice"
	"github.com/ourchive/ourchive/internal/hubsession"
	"github.com/ourchive/ourchive/internal/ipc"
)

type fakeEngine struct {
	board   *agentstatus.Board
	mu      sync.Mutex
	added   []string
	removed []string
	retry   []string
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
func (f *fakeEngine) ForgetHub(u string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, u)
	f.board.Remove(u)
	return nil
}

// serve runs a stand-in service on socket until the returned stop is called.
func serve(t *testing.T, socket string, e *fakeEngine, hubs string) func() {
	t.Helper()
	return serveAs(t, socket, "stand-in", e, hubs, "")
}

// serveAs runs a stand-in service called name. A sessionsPath also serves hub sessions, the
// proxy and device keys (in an identity folder beside it), as the app's own service does.
func serveAs(t *testing.T, socket, name string, e *fakeEngine, hubs, sessionsPath string) func() {
	t.Helper()
	stop, _, _ := serveApp(t, socket, name, e, hubs, sessionsPath)
	return stop
}

// serveApp is serveAs that also returns the service's session store and its service.info.
func serveApp(t *testing.T, socket, name string, e *fakeEngine, hubs, sessionsPath string) (func(), *hubsession.Store, *serviceInfo) {
	t.Helper()
	l, err := ipc.Listen(socket)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := ipc.NewServer(name, version)
	hostservice.Register(s, e, hostservice.Options{HubsDir: hubs})
	var store *hubsession.Store
	info := newServiceInfo()
	if sessionsPath != "" {
		store, err = hubsession.Open(sessionsPath)
		if err != nil {
			t.Fatal(err)
		}
		hubsession.Register(ctx, s, store, hubsession.ProxyOptions{ClientVersion: version})
		ring, err := devicekeys.Open(devicekeys.Options{Dir: filepath.Join(filepath.Dir(sessionsPath), "identity")})
		if err != nil {
			t.Fatal(err)
		}
		devicekeys.Register(s, devicekeys.NewKeeper(ring, store))
		info.register(s)
	}
	done := make(chan struct{})
	go func() { _ = s.Serve(ctx, l); close(done) }()
	return func() { cancel(); <-done }, store, info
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

	// The window's reconnect loop calls spawnService from its own goroutine. The test starts the
	// stand-in again only once it's asked to, so a reconnect can't find it already back and
	// skip the spawn.
	var spawned atomic.Int32
	spawnAsked := make(chan struct{}, 1)
	spawnService = func() error {
		spawned.Add(1)
		select {
		case spawnAsked <- struct{}{}:
		default:
		}
		return nil
	}
	t.Cleanup(func() { spawnService = func() error { return nil } })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, hello, err := connectService(ctx, socket)
	if err != nil || hello.Service != "stand-in" || spawned.Load() != 0 {
		t.Fatalf("connectService: %v %+v spawned=%d", err, hello, spawned.Load())
	}
	a := newRemoteAgent(c, hello, socket)
	a.start()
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

	// The service goes away: the window starts it again, reconnects and catches up.
	stop()
	e.board.Update("https://d.example", func(h *agentstatus.HubStatus) { h.State = agentstatus.StateConnected })
	select {
	case <-spawnAsked:
	case <-time.After(5 * time.Second):
		t.Fatal("a vanished service wasn't restarted")
	}
	stop = serve(t, socket, e, hubs)
	defer stop()
	waitFor(t, "a reconnect", func() bool { return len(a.Status()) == 2 })
}

// shortDir is a temporary folder with a short path: AF_UNIX socket paths are limited.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "oc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// The app's own service keeps hub sessions: the window proxies through it, a sign-in captured
// there shows up in the window, and the window reloads the list after the service restarts.
func TestWindowUsesTheServiceSessions(t *testing.T) {
	dir := shortDir(t)
	socket := filepath.Join(dir, "s.sock")
	sessionsPath := filepath.Join(dir, "sessions.json")
	e := &fakeEngine{board: agentstatus.NewBoard()}
	stop := serveAs(t, socket, serviceName, e, filepath.Join(dir, "hubs"), sessionsPath)

	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/login":
			http.SetCookie(w, &http.Cookie{Name: hubsession.CookieName, Value: "sid-1", Path: "/"})
			_, _ = io.WriteString(w, `{}`)
		default:
			ck, _ := r.Cookie(hubsession.CookieName)
			val := ""
			if ck != nil {
				val = ck.Value
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"session": val})
		}
	}))
	defer hub.Close()

	spawnService = func() error { return nil }
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, hello, err := connectService(ctx, socket)
	if err != nil {
		t.Fatal(err)
	}
	a := newRemoteAgent(c, hello, socket)
	sessions, device := serviceSessions(ctx, a)
	if sessions == nil || device == nil {
		t.Fatal("the app's own service should keep the sessions and device keys")
	}
	a.start()
	defer a.close(false)
	changed := make(chan struct{}, 4)
	sessions.SetHooks(hubsession.Hooks{Changed: func() { changed <- struct{}{} }})

	get := func(path string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		sessions.Proxy(rec, httptest.NewRequest(http.MethodGet, path, nil), hub.URL)
		if rec.Code != http.StatusOK || len(rec.Header().Values("Set-Cookie")) != 0 {
			t.Fatalf("%s: %d %v", path, rec.Code, rec.Header())
		}
		return rec.Body.String()
	}
	get("/api/auth/login")
	select {
	case <-changed:
	case <-time.After(2 * time.Second):
		t.Fatal("the window wasn't told about the sign-in")
	}
	if !sessions.SignedIn(hub.URL) || !strings.Contains(get("/api/echo"), "sid-1") {
		t.Fatal("the session captured by the service should be used and shown")
	}
	if data, _ := os.ReadFile(sessionsPath); !strings.Contains(string(data), "sid-1") {
		t.Fatalf("the service should have saved the session: %s", data)
	}

	// The service restarts with a session the window hasn't heard of: it reloads the list.
	stop()
	store, _ := hubsession.Open(sessionsPath)
	_ = store.Set("https://other.example", "sid-2", time.Time{})
	stop = serveAs(t, socket, serviceName, e, filepath.Join(dir, "hubs"), sessionsPath)
	defer stop()
	waitFor(t, "the reloaded sessions", func() bool { return sessions.SignedIn("https://other.example") })
}

// `ourchive-agent run` answers the socket but keeps no app sessions: the window keeps its own.
func TestWindowKeepsSessionsWithTheCLIService(t *testing.T) {
	dir := shortDir(t)
	socket := filepath.Join(dir, "s.sock")
	defer serveAs(t, socket, "ourchive-agent", &fakeEngine{board: agentstatus.NewBoard()}, filepath.Join(dir, "hubs"), "")()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, hello, err := connectService(ctx, socket)
	if err != nil {
		t.Fatal(err)
	}
	a := newRemoteAgent(c, hello, socket)
	defer a.close(false)
	if s, d := serviceSessions(ctx, a); s != nil || d != nil {
		t.Fatalf("sessions and device keys should stay in the window, got %T, %T", s, d)
	}
}

// serveWithShutdown runs a stand-in service called name that offers "shutdown", as the app's own
// service does. It returns a channel closed when shutdown is asked for, and a stop function.
func serveWithShutdown(t *testing.T, socket, name string) (<-chan struct{}, func()) {
	t.Helper()
	l, err := ipc.Listen(socket)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	asked := make(chan struct{})
	var once sync.Once
	s := ipc.NewServer(name, version)
	hostservice.Register(s, &fakeEngine{board: agentstatus.NewBoard()}, hostservice.Options{
		HubsDir: filepath.Join(filepath.Dir(socket), "hubs"),
		Shutdown: func() {
			once.Do(func() { close(asked) })
			cancel()
		},
	})
	done := make(chan struct{})
	go func() { _ = s.Serve(ctx, l); close(done) }()
	return asked, func() { cancel(); <-done }
}

// Quitting the app stops its own service, even while the window is following its status: the
// loop's connection closing must not swallow the shutdown. `ourchive-agent run` is left alone.
func TestQuitStopsTheAppsOwnService(t *testing.T) {
	spawned := 0
	spawnService = func() error { spawned++; return nil }
	t.Cleanup(func() { spawnService = func() error { return nil } })

	for _, tc := range []struct {
		name     string
		wantStop bool
	}{
		{serviceName, true},
		{"ourchive-agent", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket := filepath.Join(shortDir(t), "s.sock")
			asked, stop := serveWithShutdown(t, socket, tc.name)
			defer stop()

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			c, hello, err := connectService(ctx, socket)
			if err != nil {
				t.Fatal(err)
			}
			a := newRemoteAgent(c, hello, socket)
			a.start()
			// Let the loop subscribe, as it does while the window runs.
			time.Sleep(200 * time.Millisecond)
			a.close(true)

			select {
			case <-asked:
				if !tc.wantStop {
					t.Fatal("quitting the window stopped `ourchive-agent run`")
				}
			case <-time.After(2 * time.Second):
				if tc.wantStop {
					t.Fatal("quitting the window left the app's own service running")
				}
			}
			if spawned != 0 {
				t.Fatalf("the service was started again %d times while quitting", spawned)
			}
		})
	}
}

// The service signs in by itself (key sign-in, renewals) while the window runs: the window hears
// about it from the "keys" event and shows the hub signed in.
func TestWindowHearsTheServiceSignIn(t *testing.T) {
	dir := shortDir(t)
	socket := filepath.Join(dir, "s.sock")
	stop, store, _ := serveApp(t, socket, serviceName, &fakeEngine{board: agentstatus.NewBoard()}, filepath.Join(dir, "hubs"), filepath.Join(dir, "sessions.json"))
	defer stop()
	spawnService = func() error { return nil }
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, hello, err := connectService(ctx, socket)
	if err != nil {
		t.Fatal(err)
	}
	a := newRemoteAgent(c, hello, socket)
	sessions, _ := serviceSessions(ctx, a)
	changed := make(chan struct{}, 8)
	sessions.SetHooks(hubsession.Hooks{Changed: func() { changed <- struct{}{} }})
	a.start()
	defer a.close(false)
	time.Sleep(200 * time.Millisecond) // let the loop subscribe

	if err := store.Set("https://hub.example", "sid-key", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
	case <-time.After(3 * time.Second):
		t.Fatal("the window wasn't told about the service's sign-in")
	}
	if !sessions.SignedIn("https://hub.example") {
		t.Fatal("the window doesn't show the service's sign-in")
	}
}

// Quit in the service's tray tells the window to exit; the window doesn't start the service
// again, and it knows the service shows the tray.
func TestServiceQuitClosesTheWindow(t *testing.T) {
	spawned := 0
	spawnService = func() error { spawned++; return nil }
	t.Cleanup(func() { spawnService = func() error { return nil } })

	dir := shortDir(t)
	socket := filepath.Join(dir, "s.sock")
	stop, _, info := serveApp(t, socket, serviceName, &fakeEngine{board: agentstatus.NewBoard()}, filepath.Join(dir, "hubs"), filepath.Join(dir, "sessions.json"))
	info.setTray(true)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, hello, err := connectService(ctx, socket)
	if err != nil {
		t.Fatal(err)
	}
	if shown, err := serviceTrayShown(ctx, c); err != nil || !shown {
		t.Fatalf("service.info tray = %v, %v", shown, err)
	}
	a := newRemoteAgent(c, hello, socket)
	quit := make(chan struct{})
	a.setOnQuit(func() { close(quit) })
	a.start()
	defer a.close(false)
	time.Sleep(200 * time.Millisecond) // let the loop sign up for the event

	stopped := false
	info.quit("Quit in the tray", func() { stopped = true; stop() })
	select {
	case <-quit:
	case <-time.After(3 * time.Second):
		t.Fatal("the window wasn't told to quit")
	}
	if !stopped {
		t.Fatal("the service didn't stop")
	}
	time.Sleep(500 * time.Millisecond)
	if spawned != 0 {
		t.Fatalf("the window started the service again %d times after it quit", spawned)
	}
	info.quit("again", func() { t.Fatal("quit ran twice") })
}
