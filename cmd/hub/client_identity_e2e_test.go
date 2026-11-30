package main

// End-to-end test for identity phase 3: the app's backend (clientcore, as the
// window uses it through /_client and the /api proxy) against a real hub
// served over HTTP. Hub sessions and the proxy run in a stand-in background
// service on a local socket, as on desktop (design §10).

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ourchive/ourchive/internal/auth"
	"github.com/ourchive/ourchive/internal/clientcore"
	"github.com/ourchive/ourchive/internal/clientidentity"
	"github.com/ourchive/ourchive/internal/devicekeys"
	"github.com/ourchive/ourchive/internal/hubidentity"
	"github.com/ourchive/ourchive/internal/hubsession"
	"github.com/ourchive/ourchive/internal/identity"
	"github.com/ourchive/ourchive/internal/ipc"
)

type e2eShell struct {
	saveTo string

	mu     sync.Mutex
	opened []string // links handed to the default browser
}

func (s *e2eShell) OpenExternal(link string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.opened = append(s.opened, link)
	return nil
}

// takeOpened returns the links opened since the last call.
func (s *e2eShell) takeOpened() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.opened
	s.opened = nil
	return out
}

func (s *e2eShell) SaveFileDialog(string) (string, error) { return s.saveTo, nil }
func (s *e2eShell) Notify(string, string)                 {}
func (s *e2eShell) ShowWindow()                           {}

// appDevice is one install of the app: its own state, identity dir and preferences.
type appDevice struct {
	t        *testing.T
	dir      string
	core     *clientcore.Core
	sessions hubsession.Sessions
	h        http.Handler
	shell    *e2eShell
}

// serviceLink is the window's connection to the stand-in background service.
type serviceLink struct {
	client *ipc.Client
	socket string
}

func (l *serviceLink) Call(ctx context.Context, method string, params, result any) error {
	return l.client.Call(ctx, method, params, result)
}

func (l *serviceLink) DialProxy(ctx context.Context) (net.Conn, error) {
	return ipc.DialUpgrade(ctx, l.socket, hubsession.MethodProxy)
}

// startAppService runs a background service's hub sessions, proxy and device keys (sessions.json
// and identity/device.* in dir) and returns the window's view of them.
func startAppService(t *testing.T, dir string) (hubsession.Sessions, *devicekeys.Remote) {
	t.Helper()
	sockDir, err := os.MkdirTemp("", "oc") // short: AF_UNIX paths are limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	socket := filepath.Join(sockDir, "s.sock")
	l, err := ipc.Listen(socket)
	if err != nil {
		t.Fatal(err)
	}
	store, err := hubsession.Open(filepath.Join(dir, "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	ring, err := devicekeys.Open(devicekeys.Options{Dir: filepath.Join(dir, "identity")})
	if err != nil {
		t.Fatal(err)
	}
	keeper := devicekeys.NewKeeper(ring, store)
	ctx, cancel := context.WithCancel(context.Background())
	srv := ipc.NewServer("ourchive-service", "test")
	proxy := hubsession.Register(ctx, srv, store, hubsession.ProxyOptions{ClientVersion: "test"})
	proxy.SetHooks(hubsession.Hooks{Unauthorized: keeper.Unauthorized})
	devicekeys.Register(srv, keeper)
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx, l); close(done) }()
	go keeper.Run(ctx)
	client, err := ipc.Dial(ctx, socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close(); cancel(); <-done })
	link := &serviceLink{client: client, socket: socket}
	remote := hubsession.NewRemote(link)
	if err := remote.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	device := devicekeys.NewRemote(link)
	if err := device.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	return remote, device
}

func newAppDevice(t *testing.T, dir, name string) *appDevice {
	t.Helper()
	shell := &e2eShell{saveTo: filepath.Join(dir, "backup.ourchive")}
	sessions, device := startAppService(t, dir)
	core, err := clientcore.New(clientcore.Options{
		StatePath:       filepath.Join(dir, "state.json"),
		Sessions:        sessions,
		Device:          device,
		Version:         "test",
		Shell:           shell,
		IdentityDir:     filepath.Join(dir, "identity"),
		PreferencesPath: filepath.Join(dir, "preferences.toml"),
		DeviceName:      name,
		IdentityKDF:     &identity.KDFParams{Memory: 64, Time: 1, Threads: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(core.Close)
	return &appDevice{t: t, dir: dir, core: core, sessions: sessions, h: core.Handler(http.NotFoundHandler()), shell: shell}
}

// dropSession forgets the app's session for a saved hub, as if it had expired.
func (d *appDevice) dropSession(hubID string) {
	d.t.Helper()
	for _, h := range d.core.Snapshot().Hubs {
		if h.ID == hubID {
			if err := d.sessions.Clear(context.Background(), h.URL); err != nil {
				d.t.Fatal(err)
			}
			return
		}
	}
	d.t.Fatalf("no saved hub %s", hubID)
}

// do calls the app like the bundled UI does.
func (d *appDevice) do(method, path string, body any) (int, map[string]any) {
	d.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("X-Ourchive-Client", "1")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	d.h.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (d *appDevice) must(method, path string, body any, want int) map[string]any {
	d.t.Helper()
	code, out := d.do(method, path, body)
	if code != want {
		d.t.Fatalf("%s %s: %d %v (want %d)", method, path, code, out, want)
	}
	return out
}

func (d *appDevice) state() clientcore.State { return d.core.Snapshot() }

// signedInEmail asks the hub, through the app's proxy, who this device is signed in as.
func (d *appDevice) signedInEmail() string {
	_, out := d.do(http.MethodGet, "/api/auth/status", nil)
	if u, ok := out["user"].(map[string]any); ok {
		email, _ := u["email"].(string)
		return email
	}
	return ""
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestClientIdentityEndToEnd(t *testing.T) {
	ctx := context.Background()
	app, h := setupTestHub(t)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	admin, err := app.authSvc.SetupHostAdmin(ctx, "admin@example.com", "", "Admin", "password1234")
	if err != nil {
		t.Fatal(err)
	}
	newInvite := func() string {
		k, err := app.authSvc.CreateInviteKey(ctx, admin, auth.CreateInviteRequest{Role: auth.RoleMember, MaxUses: 1}, false)
		if err != nil {
			t.Fatal(err)
		}
		return k.Code
	}

	// --- Device A: create an identity and join with an invite link. ---
	a := newAppDevice(t, t.TempDir(), "laptop")
	if st := a.state(); st.Identity == nil || st.Identity.State != clientidentity.StateNone {
		t.Fatalf("fresh app identity = %+v", st.Identity)
	}
	created := a.must(http.MethodPost, "/_client/identity/create", map[string]any{
		"display_name": "Ada", "email": "ada@example.com", "password": "correct horse battery",
	}, http.StatusCreated)
	if words := strings.Fields(created["phrase"].(string)); len(words) != 24 {
		t.Fatalf("phrase = %v", created["phrase"])
	}

	preview := a.must(http.MethodPost, "/_client/identity/join/preview", map[string]any{"input": srv.URL + "/join#" + newInvite()}, http.StatusOK)
	pv := preview["preview"].(map[string]any)
	if pv["hub_name"] != "test-hub" || pv["hub_id"] != app.identitySvc.HubID() || pv["profile"].(map[string]any)["email"] != "ada@example.com" {
		t.Fatalf("preview = %v", preview)
	}
	if preview["remembered"] != "ask" {
		t.Fatalf("remembered = %v", preview["remembered"])
	}
	a.must(http.MethodPost, "/_client/identity/join", map[string]any{"choice": "profile", "remember": true}, http.StatusCreated)

	if got := a.signedInEmail(); got != "ada@example.com" {
		t.Fatalf("after join the proxy is signed in as %q", got)
	}
	st := a.state()
	if len(st.Hubs) != 1 || !st.Hubs[0].IdentityLinked || !st.Hubs[0].SignedIn || len(st.Identity.Hubs) != 1 || st.PendingJoin != nil {
		t.Fatalf("state after join = %+v", st)
	}
	hubID := st.Hubs[0].ID
	if prefsFile, _ := os.ReadFile(filepath.Join(a.dir, "preferences.toml")); !strings.Contains(string(prefsFile), `identity = "profile"`) {
		t.Fatalf("remembered choice not written to preferences.toml:\n%s", prefsFile)
	}

	// --- Lock, lose the session, unlock: the app signs in again with its device key. ---
	a.must(http.MethodPost, "/_client/identity/lock", nil, http.StatusOK)
	if a.state().Identity.State != clientidentity.StateLocked {
		t.Fatal("lock")
	}
	a.dropSession(hubID)
	if a.signedInEmail() != "" {
		t.Fatal("session should be gone")
	}
	if code, _ := a.do(http.MethodPost, "/_client/identity/unlock", map[string]any{"password": "wrong password"}); code != http.StatusUnauthorized {
		t.Fatalf("wrong password: %d", code)
	}
	a.must(http.MethodPost, "/_client/identity/unlock", map[string]any{"password": "correct horse battery"}, http.StatusOK)
	waitFor(t, "key sign-in after unlock", func() bool { return a.signedInEmail() == "ada@example.com" })

	// --- The service holds the device keys: a locked identity still signs in (phase 4). ---
	a.must(http.MethodPost, "/_client/identity/lock", nil, http.StatusOK)
	a.dropSession(hubID)
	if st := a.state(); !st.Hubs[0].KeySignIn {
		t.Fatalf("hub not marked for key sign-in: %+v", st.Hubs[0])
	}
	a.must(http.MethodPost, "/_client/hubs/"+hubID+"/identity-sign-in", nil, http.StatusOK)
	if a.signedInEmail() != "ada@example.com" || !a.state().Hubs[0].SignedIn {
		t.Fatal("key sign-in while locked")
	}
	// Signing out in the hub's UI sticks: unlocking doesn't sign back in.
	a.must(http.MethodPost, "/api/auth/logout", nil, http.StatusOK)
	if a.signedInEmail() != "" {
		t.Fatal("still signed in after signing out")
	}
	a.must(http.MethodPost, "/_client/identity/unlock", map[string]any{"password": "correct horse battery"}, http.StatusOK)
	time.Sleep(300 * time.Millisecond)
	if a.signedInEmail() != "" {
		t.Fatal("unlocking signed back in to a hub the user signed out of")
	}
	a.must(http.MethodPost, "/_client/hubs/"+hubID+"/identity-sign-in", nil, http.StatusOK)
	if a.signedInEmail() != "ada@example.com" {
		t.Fatal("signing in again after a sign-out")
	}

	// --- Back up the identity file, restore it on device B. ---
	a.must(http.MethodPost, "/_client/identity/export", nil, http.StatusOK)
	backup, err := os.ReadFile(a.shell.saveTo)
	if err != nil || !bytes.HasPrefix(backup, []byte("OURCHIVE-ID")) {
		t.Fatalf("exported backup: %v", err)
	}
	b := newAppDevice(t, t.TempDir(), "desktop")
	b.must(http.MethodPost, "/_client/identity/restore-file", map[string]any{"file": backup, "password": "correct horse battery"}, http.StatusOK)
	waitFor(t, "device B to sign in after restore", func() bool { return b.signedInEmail() == "ada@example.com" })
	if st := b.state(); len(st.Hubs) != 1 || !st.Hubs[0].IdentityLinked {
		t.Fatalf("device B hubs = %+v", st.Hubs)
	}
	// After a restart the identity is locked, but the app still knows which hubs it's on.
	b.core.Close()
	b = newAppDevice(t, b.dir, "desktop")
	if st := b.state(); st.Identity.State != clientidentity.StateLocked || !st.Hubs[0].IdentityLinked {
		t.Fatalf("restarted device B: identity %s, hubs %+v", st.Identity.State, st.Hubs)
	}

	// The hub now lists both devices, and device A still signs in.
	var userID string
	for _, u := range mustUsers(t, app) {
		if u.Email == "ada@example.com" {
			userID = u.ID
		}
	}
	info, err := app.identitySvc.ForUser(ctx, userID)
	if err != nil || len(info.Devices) != 2 || len(info.Keys) != 1 {
		t.Fatalf("hub identity for Ada = %+v, %v", info, err)
	}
	for _, d := range info.Devices {
		if !d.InRoster {
			t.Fatalf("device %s not in the device list", d.Name)
		}
	}
	a.dropSession(hubID)
	a.must(http.MethodPost, "/_client/hubs/"+hubID+"/identity-sign-in", nil, http.StatusOK)
	if a.signedInEmail() != "ada@example.com" {
		t.Fatal("device A should still sign in after B was added")
	}

	// --- ourchive://join only fills in the prompt. ---
	if err := a.core.HandleDeepLink("ourchive://join?hub=" + url.QueryEscape(srv.URL) + "&invite=ZZZZ"); err != nil {
		t.Fatal(err)
	}
	if pj := a.state().PendingJoin; pj == nil || pj.HubURL != srv.URL {
		t.Fatalf("pending join = %+v", pj)
	}
	if out := a.must(http.MethodPost, "/_client/identity/join/preview", map[string]any{}, http.StatusOK); out["preview"].(map[string]any)["member"] != true {
		t.Fatalf("preview of a hub already joined = %v", out)
	}
	a.must(http.MethodPost, "/_client/identity/join/cancel", nil, http.StatusOK)
	if a.state().PendingJoin != nil {
		t.Fatal("cancel should clear the prompt")
	}

	// --- Device C: link an existing web account. ---
	if _, err := app.authSvc.CreateUserWithOptions(ctx, auth.CreateUserOptions{Email: "web@example.com", DisplayName: "Web", Password: "password1234", IdentityMode: "email_only"}); err != nil {
		t.Fatal(err)
	}
	c := newAppDevice(t, t.TempDir(), "tablet")
	c.must(http.MethodPost, "/_client/identity/create", map[string]any{"display_name": "Web", "email": "web@example.com", "password": "another long password"}, http.StatusCreated)
	hub := c.must(http.MethodPost, "/_client/hubs", map[string]any{"url": srv.URL, "activate": true}, http.StatusCreated)
	if code, _ := c.do(http.MethodPost, "/_client/hubs/"+hub["id"].(string)+"/link", nil); code != http.StatusBadRequest {
		t.Fatalf("link before signing in: %d", code)
	}
	c.must(http.MethodPost, "/api/auth/login", map[string]any{"identifier": "web@example.com", "password": "password1234"}, http.StatusOK)
	c.must(http.MethodPost, "/_client/hubs/"+hub["id"].(string)+"/link", nil, http.StatusOK)
	if st := c.state(); !st.Hubs[0].IdentityLinked || c.signedInEmail() != "web@example.com" {
		t.Fatalf("after link = %+v", st.Hubs)
	}
	c.dropSession(hub["id"].(string))
	c.must(http.MethodPost, "/_client/hubs/"+hub["id"].(string)+"/identity-sign-in", nil, http.StatusOK)
	if c.signedInEmail() != "web@example.com" {
		t.Fatal("key sign-in after link")
	}

	// --- Keep unlocked (Windows DPAPI): a restart opens the identity and signs in. ---
	if clientidentity.SecureStoreAvailable() {
		a.must(http.MethodPost, "/_client/identity/keep-unlocked", map[string]any{"keep": true}, http.StatusOK)
		a.core.Close()
		a2 := newAppDevice(t, a.dir, "laptop")
		if a2.state().Identity.State != clientidentity.StateUnlocked {
			t.Fatal("keep-unlocked restart should start unlocked")
		}
		if prefsFile, _ := os.ReadFile(filepath.Join(a.dir, "preferences.toml")); !strings.Contains(string(prefsFile), `keep_unlocked = "yes"`) {
			t.Fatalf("keep-unlocked answer not written:\n%s", prefsFile)
		}
		a = a2
	}

	// --- A hub that changes its key is refused (§8.1). ---
	_, otherKey, _ := ed25519.GenerateKey(rand.Reader)
	impostor, _ := hubidentity.New(app.store, app.authSvc, otherKey)
	app.identitySvc = impostor // /api/health now reports a different hub key at the same address
	a.dropSession(hubID)
	if code, out := a.do(http.MethodPost, "/_client/hubs/"+hubID+"/identity-sign-in", nil); code != http.StatusConflict || !strings.Contains(out["error"].(string), "identity key has changed") {
		t.Fatalf("changed hub key: %d %v", code, out)
	}
}

func mustUsers(t *testing.T, app *hubApp) []auth.User {
	t.Helper()
	users, err := app.authSvc.ListUsers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return users
}
