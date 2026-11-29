package hubsession

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ourchive/ourchive/internal/hubaddr"
	"github.com/ourchive/ourchive/internal/ipc"
)

func TestStoreKeepsSessionsPrivatelyByHubAddress(t *testing.T) {
	path := filepath.Join(t.TempDir(), "client", "sessions.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Set("https://Archive.Example.com/", "tok-a", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("http://localhost:8080", "tok-b", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("http://nas.lan", "tok-c", time.Time{}); !errors.Is(err, hubaddr.ErrInsecure) {
		t.Fatalf("a plain http hub elsewhere must be refused, got %v", err)
	}
	if err := s.Set("https://archive.example.com", "", time.Time{}); err == nil {
		t.Fatal("an empty token must be refused")
	}
	_ = s.Set("https://old.example", "tok-old", time.Now().Add(-time.Minute))

	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if tok, ok := reopened.Token("https://archive.example.com"); !ok || tok != "tok-a" {
		t.Fatalf("session not kept under the normalized address: %q %v", tok, ok)
	}
	if _, ok := reopened.Token("https://old.example"); ok {
		t.Fatal("an expired session must not be returned")
	}
	list := reopened.List()
	if len(list) != 2 || list[0].Token != "" || list[1].Token != "" {
		t.Fatalf("List must name unexpired hubs without tokens: %+v", list)
	}
	if runtime.GOOS != "windows" {
		if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
			t.Fatalf("sessions.json must be 0600, got %v", info.Mode().Perm())
		}
	}
	_ = reopened.Clear("https://archive.example.com")
	if _, ok := reopened.Token("https://archive.example.com"); ok {
		t.Fatal("Clear should forget the session")
	}
}

func TestImportOnlyFillsGaps(t *testing.T) {
	s, _ := Open("")
	_ = s.Set("https://a.example", "current", time.Time{})
	n, err := s.Import([]Entry{
		{HubURL: "https://a.example", Token: "older"},
		{HubURL: "https://b.example", Token: "moved"},
		{HubURL: "https://c.example", Token: "stale", Expires: time.Now().Add(-time.Hour)},
		{HubURL: "http://nas.lan", Token: "insecure"},
		{HubURL: "https://d.example"},
	})
	if err != nil || n != 1 {
		t.Fatalf("Import = %d, %v; want 1", n, err)
	}
	if tok, _ := s.Token("https://a.example"); tok != "current" {
		t.Fatalf("Import must not replace a session the store already has, got %q", tok)
	}
	if tok, _ := s.Token("https://b.example"); tok != "moved" {
		t.Fatalf("Import should save a missing session, got %q", tok)
	}
}

// fakeHub sets and clears the session cookie, echoes the cookie it got, and tries to speak for
// the service with the internal headers.
func fakeHub(t *testing.T) *httptest.Server {
	t.Helper()
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/login":
			http.SetCookie(w, &http.Cookie{Name: CookieName, Value: "sid", Path: "/", MaxAge: 3600})
		case "/api/auth/logout":
			http.SetCookie(w, &http.Cookie{Name: CookieName, Value: "", Path: "/", MaxAge: -1})
		case "/api/spoof":
			w.Header().Set(HeaderSession, "set 0")
			w.Header().Set(HeaderUnreachable, "fake")
		case "/api/upload":
			b, _ := io.ReadAll(r.Body)
			_, _ = io.WriteString(w, "got "+string(rune('0'+len(b)%10)))
			return
		}
		ck, _ := r.Cookie(CookieName)
		val := "-"
		if ck != nil {
			val = ck.Value
		}
		_, _ = io.WriteString(w, val+"|"+r.Header.Get(HeaderHub)+"|"+r.Header.Get("Origin"))
	}))
	t.Cleanup(h.Close)
	return h
}

type testLink struct {
	client *ipc.Client
	socket string
}

func (l *testLink) Call(ctx context.Context, method string, params, result any) error {
	return l.client.Call(ctx, method, params, result)
}

func (l *testLink) DialProxy(ctx context.Context) (net.Conn, error) {
	return ipc.DialUpgrade(ctx, l.socket, MethodProxy)
}

// startService runs Register on a socket and returns the window's Remote and the service store.
func startService(t *testing.T) (*Remote, *Store, string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "hs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s.sock")
	l, err := ipc.Listen(socket)
	if err != nil {
		t.Fatal(err)
	}
	store, _ := Open(filepath.Join(dir, "sessions.json"))
	ctx, cancel := context.WithCancel(context.Background())
	srv := ipc.NewServer("test", "1")
	Register(ctx, srv, store, ProxyOptions{ClientVersion: "1"})
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx, l); close(done) }()
	c, err := ipc.Dial(ctx, socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(); cancel(); <-done })
	r := NewRemote(&testLink{client: c, socket: socket})
	if err := r.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	return r, store, socket
}

func proxied(t *testing.T, s Sessions, method, path, hubURL string, body io.Reader, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, body)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.Proxy(rec, req, hubURL)
	return rec
}

func TestRemoteSessionsLiveInTheService(t *testing.T) {
	hub := fakeHub(t)
	r, store, _ := startService(t)
	changes := 0
	r.SetHooks(Hooks{Changed: func() { changes++ }})

	rec := proxied(t, r, http.MethodPost, "/api/auth/login", hub.URL, nil, map[string]string{"Cookie": CookieName + "=forged", "Origin": "wails://wails"})
	if rec.Code != http.StatusOK || rec.Header().Get("Set-Cookie") != "" || rec.Header().Get(HeaderSession) != "" {
		t.Fatalf("login through the service: %d %v", rec.Code, rec.Header())
	}
	if !r.SignedIn(hub.URL) || changes != 1 {
		t.Fatalf("the window should know about the sign-in at once (changes=%d)", changes)
	}
	if tok, ok := store.Token(hub.URL); !ok || tok != "sid" {
		t.Fatalf("the service should hold the session, got %q", tok)
	}
	// The service's session is sent; the webview's cookie, origin and the internal header aren't.
	if got := proxied(t, r, http.MethodGet, "/api/echo", hub.URL, nil, map[string]string{"Cookie": CookieName + "=forged", "Origin": "wails://wails"}).Body.String(); got != "sid||" {
		t.Fatalf("hub saw %q", got)
	}
	if csp := proxied(t, r, http.MethodGet, "/api/echo", hub.URL, nil, nil).Header().Get("Content-Security-Policy"); csp != "default-src 'none'; sandbox" {
		t.Fatalf("CSP %q", csp)
	}

	// A hub can't fake a sign-in or an outage through the internal headers.
	_ = r.Clear(context.Background(), hub.URL)
	unreachable := 0
	r.SetHooks(Hooks{Unreachable: func(string, error) { unreachable++ }})
	rec = proxied(t, r, http.MethodGet, "/api/spoof", hub.URL, nil, nil)
	if r.SignedIn(hub.URL) || unreachable != 0 || rec.Header().Get(HeaderSession) != "" {
		t.Fatalf("a hub's own %s header must be ignored", HeaderSession)
	}

	// Token, Set, Import go through the service.
	ctx := context.Background()
	if err := r.Set(ctx, "https://b.example", "tok-b", time.Time{}); err != nil || !r.SignedIn("https://b.example") {
		t.Fatalf("Set: %v", err)
	}
	if tok, ok := r.Token(ctx, "https://b.example"); !ok || tok != "tok-b" {
		t.Fatalf("Token = %q %v", tok, ok)
	}
	if err := r.Set(ctx, "http://nas.lan", "x", time.Time{}); err == nil {
		t.Fatal("the service must refuse an insecure hub address")
	}
	if err := r.Import(ctx, []Entry{{HubURL: "https://c.example", Token: "tok-c"}}); err != nil || !r.SignedIn("https://c.example") {
		t.Fatalf("Import: %v", err)
	}

	// A large body crosses both hops intact.
	big := strings.Repeat("x", 3<<20+7)
	if got := proxied(t, r, http.MethodPost, "/api/upload", hub.URL, strings.NewReader(big), nil).Body.String(); got != "got "+string(rune('0'+len(big)%10)) {
		t.Fatalf("upload: %q", got)
	}

	// Logout clears the service's session and the window's view of it.
	_ = r.Set(ctx, hub.URL, "sid", time.Time{})
	proxied(t, r, http.MethodPost, "/api/auth/logout", hub.URL, nil, nil)
	if r.SignedIn(hub.URL) {
		t.Fatal("logout should clear the window's view")
	}
	if _, ok := store.Token(hub.URL); ok {
		t.Fatal("logout should clear the service's session")
	}
}

func TestServiceProxyChecksWhatTheWindowAsks(t *testing.T) {
	_, _, socket := startService(t)
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return ipc.DialUpgrade(ctx, socket, MethodProxy)
		},
	}}
	do := func(path, hub string) int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, "http://service"+path, nil)
		if hub != "" {
			req.Header.Set(HeaderHub, hub)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := do("/api/echo", ""); code != http.StatusBadRequest {
		t.Fatalf("no hub: %d", code)
	}
	if code := do("/api/echo", "http://nas.lan"); code != http.StatusBadRequest {
		t.Fatalf("insecure hub: %d", code)
	}
	if code := do("/_client/state", "https://a.example"); code != http.StatusNotFound {
		t.Fatalf("only /api and /downloads may be proxied: %d", code)
	}
	if code := do("/api/%2e%2e/admin", "https://a.example"); code != http.StatusNotFound {
		t.Fatalf("an encoded .. must not leave /api: %d", code)
	}
	for _, p := range []string{"/api/../admin", "/downloads/./x"} {
		if forwardable(p) {
			t.Errorf("%s must not be forwardable", p)
		}
	}
	if !forwardable("/downloads/a..b.zip") || !forwardable("/api/vfs/list") {
		t.Error("ordinary paths must be forwardable")
	}
}

func TestUnreachableHubIsReportedToTheWindow(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()
	r, _, _ := startService(t)
	var got string
	r.SetHooks(Hooks{Unreachable: func(hubURL string, err error) { got = hubURL + " " + err.Error() }})
	rec := proxied(t, r, http.MethodGet, "/api/echo", deadURL, nil, nil)
	if rec.Code != http.StatusBadGateway || !strings.HasPrefix(got, deadURL+" ") || rec.Header().Get(HeaderUnreachable) != "" {
		t.Fatalf("got %d, hook %q, headers %v", rec.Code, got, rec.Header())
	}
}

func TestLocalSessionsUseTheSameProxy(t *testing.T) {
	hub := fakeHub(t)
	store, _ := Open("")
	l := NewLocal(store, ProxyOptions{ClientVersion: "1"})
	changed := 0
	l.SetHooks(Hooks{Changed: func() { changed++ }})
	rec := proxied(t, l, http.MethodPost, "/api/auth/login", hub.URL, nil, nil)
	if rec.Header().Get(HeaderSession) != "" || rec.Header().Get("Set-Cookie") != "" {
		t.Fatalf("in-process proxying must not add internal headers or leak cookies: %v", rec.Header())
	}
	if !l.SignedIn(hub.URL) || changed != 1 {
		t.Fatalf("login should be captured (changed=%d)", changed)
	}
}

func TestParseReport(t *testing.T) {
	if in, exp, ok := parseReport("set 0"); !ok || !in || !exp.IsZero() {
		t.Fatal("set 0")
	}
	if in, exp, ok := parseReport("set 1700000000"); !ok || !in || exp.Unix() != 1700000000 {
		t.Fatal("set with expiry")
	}
	if in, _, ok := parseReport("cleared"); !ok || in {
		t.Fatal("cleared")
	}
	if _, _, ok := parseReport("set soon"); ok {
		t.Fatal("garbage must be ignored")
	}
}

// The window and the service hand the file over: each sees what the other last wrote.
func TestStoreSeesAnotherProcessesChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	a, _ := Open(path)
	b, _ := Open(path)
	if err := a.Set("https://a.example", "from-a", time.Time{}); err != nil {
		t.Fatal(err)
	}
	// Some file systems keep coarse modification times; the size differs here either way.
	if tok, ok := b.Token("https://a.example"); !ok || tok != "from-a" {
		t.Fatalf("b should read a's change, got %q %v", tok, ok)
	}
	if err := b.Set("https://b.example", "from-b-longer", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.Token("https://b.example"); !ok {
		t.Fatal("a should read b's change")
	}
	if _, ok := a.Token("https://a.example"); !ok {
		t.Fatal("b's save must keep a's session")
	}
}

// A damaged file must not keep the app from starting: it starts signed out, and the next sign-in
// replaces the file.
func TestDamagedFileStartsSignedOut(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if len(s.List()) != 0 {
		t.Fatal("a damaged file should start empty")
	}
	if err := s.Set("https://a.example", "tok", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if again, err := Open(path); err != nil || len(again.List()) != 1 {
		t.Fatalf("the next save should replace the damaged file: %v", err)
	}
}
