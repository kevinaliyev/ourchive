package devicekeys

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/ourchive/ourchive/internal/hubsession"
	"github.com/ourchive/ourchive/internal/identity"
	"github.com/ourchive/ourchive/internal/ipc"
)

// fakeHub answers key sign-in the way a hub does: it checks the certificate against the account
// key it knows, the challenge signature and the one-time nonce.
type fakeHub struct {
	t    *testing.T
	srv  *httptest.Server
	id   string
	pub  ed25519.PublicKey
	acct ed25519.PublicKey

	mu       sync.Mutex
	nonces   map[string]bool
	sessions int
	refuse   int // a status to answer sign-ins with, 0 for none
}

func newFakeHub(t *testing.T, acct ed25519.PublicKey) *fakeHub {
	t.Helper()
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	id, err := identity.HubID(pub)
	if err != nil {
		t.Fatal(err)
	}
	h := &fakeHub{t: t, id: id, pub: pub, acct: acct, nonces: map[string]bool{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		pub := h.pub
		h.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok", "hub_id": h.id, "hub_pubkey": base64.StdEncoding.EncodeToString(pub)})
	})
	mux.HandleFunc("POST /api/identity/challenge", func(w http.ResponseWriter, r *http.Request) {
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		n := hex.EncodeToString(b)
		h.mu.Lock()
		h.nonces[n] = true
		h.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]string{"nonce": n, "hub_id": h.id})
	})
	mux.HandleFunc("POST /api/identity/session", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Cert  identity.Signed `json:"cert"`
			Nonce string          `json:"nonce"`
			Ts    int64           `json:"ts"`
			Sig   []byte          `json:"sig"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error":"bad body"}`, http.StatusBadRequest)
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.refuse != 0 {
			w.WriteHeader(h.refuse)
			_, _ = w.Write([]byte(`{"error":"this device isn't on your device list"}`))
			return
		}
		cert, err := identity.VerifyCert(req.Cert, h.id)
		if err != nil || !cert.AccountPubkey.Equal(h.acct) || !h.nonces[req.Nonce] ||
			identity.VerifyAction(cert.DevicePubkey, req.Sig, identity.ActionSignIn, h.id, req.Nonce, strconv.FormatInt(req.Ts, 10)) != nil {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"sign-in refused"}`))
			return
		}
		delete(h.nonces, req.Nonce)
		h.sessions++
		http.SetCookie(w, &http.Cookie{Name: SessionCookieName, Value: "tok-" + strconv.Itoa(h.sessions), MaxAge: 7 * 24 * 3600})
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	h.srv = httptest.NewServer(mux)
	t.Cleanup(h.srv.Close)
	return h
}

func (h *fakeHub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sessions
}

// account is a stand-in identity: an account key that certifies devices.
type account struct{ key ed25519.PrivateKey }

func newAccount() account {
	_, k, _ := ed25519.GenerateKey(rand.Reader)
	return account{key: k}
}

func (a account) pub() ed25519.PublicKey { return a.key.Public().(ed25519.PublicKey) }

func (a account) cert(t *testing.T, h *fakeHub, ring *Keyring) Cert {
	t.Helper()
	dev, err := ring.PublicKey(h.id)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := identity.IssueCert(a.key, h.id, dev, identity.KindDevice, "laptop", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return Cert{HubID: h.id, HubPubkey: h.pub, URL: h.srv.URL, Cert: signed}
}

func openRing(t *testing.T, dir string) *Keyring {
	t.Helper()
	r, err := Open(Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Ensure(); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestKeyringSignsInWithItsCertificate(t *testing.T) {
	acct := newAccount()
	hub := newFakeHub(t, acct.pub())
	dir := t.TempDir()
	ring := openRing(t, dir)
	ctx := context.Background()

	if _, err := ring.SignIn(ctx, hub.srv.URL); !errors.Is(err, ErrNoCert) {
		t.Fatalf("sign-in without a certificate = %v, want ErrNoCert", err)
	}
	if err := ring.Certify(acct.cert(t, hub, ring)); err != nil {
		t.Fatal(err)
	}
	sess, err := ring.SignIn(ctx, hub.srv.URL)
	if err != nil || sess.Token != "tok-1" || time.Until(sess.Expires) < 6*24*time.Hour {
		t.Fatalf("SignIn = %+v, %v", sess, err)
	}

	// A restart keeps the secret and the certificate; nothing in device.certs is secret.
	again, err := Open(Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := again.SignIn(ctx, hub.srv.URL); err != nil {
		t.Fatalf("sign-in after a restart: %v", err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "device.certs"))
	secret, _ := os.ReadFile(filepath.Join(dir, "device.secret"))
	if len(raw) == 0 || len(secret) == 0 {
		t.Fatal("keyring files missing")
	}
}

func TestKeyringRefusesWrongCertificates(t *testing.T) {
	acct := newAccount()
	hub := newFakeHub(t, acct.pub())
	ring := openRing(t, t.TempDir())
	good := acct.cert(t, hub, ring)

	other := openRing(t, t.TempDir())
	cases := map[string]func(c Cert) Cert{
		"another device's key": func(c Cert) Cert { return acct.cert(t, hub, other) },
		"a wrong hub key": func(c Cert) Cert {
			pub, _, _ := ed25519.GenerateKey(rand.Reader)
			c.HubPubkey = pub
			return c
		},
		"a plain http address": func(c Cert) Cert { c.URL = "http://hub.example.com"; return c },
		"a server certificate": func(c Cert) Cert {
			dev, _ := ring.PublicKey(hub.id)
			c.Cert, _ = identity.IssueCert(acct.key, hub.id, dev, identity.KindServer, "nas", time.Now())
			return c
		},
		"another hub's certificate": func(c Cert) Cert {
			pub, _, _ := ed25519.GenerateKey(rand.Reader)
			id, _ := identity.HubID(pub)
			dev, _ := ring.PublicKey(id)
			c.Cert, _ = identity.IssueCert(acct.key, id, dev, identity.KindDevice, "laptop", time.Now())
			return c
		},
	}
	for name, mutate := range cases {
		if err := ring.Certify(mutate(good)); err == nil {
			t.Errorf("Certify accepted %s", name)
		}
	}
	if len(ring.Certs()) != 0 {
		t.Fatal("a refused certificate was stored")
	}
}

func TestKeyringRefusesAHubWhoseKeyChanged(t *testing.T) {
	acct := newAccount()
	hub := newFakeHub(t, acct.pub())
	ring := openRing(t, t.TempDir())
	if err := ring.Certify(acct.cert(t, hub, ring)); err != nil {
		t.Fatal(err)
	}
	impostor, _, _ := ed25519.GenerateKey(rand.Reader)
	hub.mu.Lock()
	hub.pub = impostor
	hub.mu.Unlock()
	if _, err := ring.SignIn(context.Background(), hub.srv.URL); !errors.Is(err, ErrHubChanged) {
		t.Fatalf("sign-in to a hub with another key = %v, want ErrHubChanged", err)
	}
	if hub.count() != 0 {
		t.Fatal("the device signed a challenge for a hub it didn't recognize")
	}
}

func TestEnsureNeverReplacesAnUnreadableSecret(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "device.secret"), []byte("garbage that isn't a sealed secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := Open(Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Ensure(); err == nil {
		t.Fatal("Ensure accepted an unreadable device secret")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "device.secret")); string(b) != "garbage that isn't a sealed secret" {
		t.Fatal("Ensure replaced an existing device secret")
	}
}

func newTestKeeper(t *testing.T) (*Keeper, *hubsession.Store, *fakeHub, account) {
	t.Helper()
	acct := newAccount()
	hub := newFakeHub(t, acct.pub())
	ring := openRing(t, t.TempDir())
	store, err := hubsession.Open("")
	if err != nil {
		t.Fatal(err)
	}
	k := NewKeeper(ring, store)
	if err := k.Certify(context.Background(), acct.cert(t, hub, ring)); err != nil {
		t.Fatal(err)
	}
	return k, store, hub, acct
}

func TestKeeperSignsInAndRenews(t *testing.T) {
	k, store, hub, _ := newTestKeeper(t)
	ctx := context.Background()
	now := time.Now()
	k.now = func() time.Time { return now }

	k.renewDue(ctx)
	if tok, ok := store.Token(hub.srv.URL); !ok || tok != "tok-1" {
		t.Fatalf("after the first pass the session is %q, %v", tok, ok)
	}
	// A fresh 7-day session is left alone…
	k.renewDue(ctx)
	if hub.count() != 1 {
		t.Fatalf("signed in %d times; a fresh session must be kept", hub.count())
	}
	// …and replaced once it ends within a day.
	now = now.Add(6*24*time.Hour + time.Hour)
	k.renewDue(ctx)
	if tok, _ := store.Token(hub.srv.URL); hub.count() != 2 || tok != "tok-2" {
		t.Fatalf("session near its end not renewed: %d sign-ins, token %q", hub.count(), tok)
	}
}

func TestKeeperLeavesSignedOutHubsAlone(t *testing.T) {
	k, store, hub, _ := newTestKeeper(t)
	ctx := context.Background()
	if err := store.SignOut(hub.srv.URL); err != nil {
		t.Fatal(err)
	}
	k.renewDue(ctx)
	if hub.count() != 0 {
		t.Fatal("the keeper signed back in to a hub the user signed out of")
	}
	// Certifying again (an unlock) doesn't undo the sign-out either.
	k.Unauthorized(hub.srv.URL)
	k.renewDue(ctx)
	if hub.count() != 0 {
		t.Fatal("signed back in after a sign-out")
	}
	// Signing in on purpose does, and the keeper keeps it from then on.
	if _, err := k.SignIn(ctx, hub.srv.URL); err != nil {
		t.Fatal(err)
	}
	if store.SignedOut(hub.srv.URL) || hub.count() != 1 {
		t.Fatalf("explicit sign-in: signed out %v, %d sign-ins", store.SignedOut(hub.srv.URL), hub.count())
	}
}

func TestKeeperBacksOffAndSignsInAgainAfterARefusedSession(t *testing.T) {
	k, store, hub, _ := newTestKeeper(t)
	ctx := context.Background()
	now := time.Now()
	k.now = func() time.Time { return now }

	hub.mu.Lock()
	hub.refuse = http.StatusForbidden
	hub.mu.Unlock()
	k.renewDue(ctx)
	if v := k.Hubs(); len(v) != 1 || v[0].SignedIn || v[0].Error == "" {
		t.Fatalf("after a refusal: %+v", v)
	}
	hub.mu.Lock()
	hub.refuse = 0
	hub.mu.Unlock()
	k.renewDue(ctx)
	if _, ok := store.Token(hub.srv.URL); ok {
		t.Fatal("the keeper didn't wait after a failure")
	}
	now = now.Add(firstBackoff + time.Second)
	k.renewDue(ctx)
	if _, ok := store.Token(hub.srv.URL); !ok {
		t.Fatal("no sign-in once the wait was over")
	}

	// The hub refusing a session it handed out (it ended early) signs in again, once a minute.
	k.Unauthorized(hub.srv.URL)
	k.renewDue(ctx)
	k.Unauthorized(hub.srv.URL)
	k.renewDue(ctx)
	if hub.count() != 2 {
		t.Fatalf("%d sign-ins; want one more after the refused session, and only one", hub.count())
	}
	now = now.Add(unauthorizedGap + time.Second)
	k.Unauthorized(hub.srv.URL)
	k.renewDue(ctx)
	if hub.count() != 3 {
		t.Fatalf("%d sign-ins after the minute passed", hub.count())
	}
}

func TestKeeperForgetsRemovedHubs(t *testing.T) {
	k, store, hub, _ := newTestKeeper(t)
	if err := k.Forget(context.Background(), hub.srv.URL); err != nil {
		t.Fatal(err)
	}
	k.renewDue(context.Background())
	if _, ok := store.Token(hub.srv.URL); ok || k.Has(hub.srv.URL) {
		t.Fatal("the keeper signed in to a hub whose certificate was forgotten")
	}
}

// TestRemoteDrivesTheServiceKeeper runs the device methods over a real local socket, the way the
// window drives the background service.
func TestRemoteDrivesTheServiceKeeper(t *testing.T) {
	acct := newAccount()
	hub := newFakeHub(t, acct.pub())
	dir := t.TempDir()
	ring, err := Open(Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	store, _ := hubsession.Open("")
	keeper := NewKeeper(ring, store)

	sockDir, err := os.MkdirTemp("", "dk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	l, err := ipc.Listen(filepath.Join(sockDir, "s.sock"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := ipc.NewServer("ourchive-service", "test")
	Register(srv, keeper)
	go func() { _ = srv.Serve(ctx, l) }()
	go keeper.Run(ctx)
	client, err := ipc.Dial(ctx, filepath.Join(sockDir, "s.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	remote := NewRemote(client)

	if _, err := remote.PublicKey(ctx, hub.id); !errors.Is(err, ErrNoDevice) {
		t.Fatalf("PublicKey before Ensure = %v, want ErrNoDevice", err)
	}
	if err := remote.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	dev, err := remote.PublicKey(ctx, hub.id)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Call(ctx, MethodSubscribe, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := remote.SignIn(ctx, hub.srv.URL); !errors.Is(err, ErrNoCert) {
		t.Fatalf("SignIn before a certificate = %v, want ErrNoCert", err)
	}

	signed, _ := identity.IssueCert(acct.key, hub.id, dev, identity.KindDevice, "laptop", time.Now())
	if err := remote.Certify(ctx, Cert{HubID: hub.id, HubPubkey: hub.pub, URL: hub.srv.URL, Cert: signed}); err != nil {
		t.Fatal(err)
	}
	if !remote.Has(hub.srv.URL) {
		t.Fatal("Has after Certify")
	}
	// The keeper signs in by itself, and the window hears about it.
	select {
	case ev := <-client.Events():
		if ev.Event != EventKeys {
			t.Fatalf("event %q", ev.Event)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no keys event")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, ok := store.Token(hub.srv.URL); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the service didn't sign in after getting a certificate")
		}
		time.Sleep(20 * time.Millisecond)
	}

	hub.mu.Lock()
	hub.refuse = http.StatusForbidden
	hub.mu.Unlock()
	var he *HubError
	if _, err := remote.SignIn(ctx, hub.srv.URL); !errors.As(err, &he) || he.Status != http.StatusForbidden {
		t.Fatalf("a hub's 403 over the socket = %v", err)
	}

	fresh := NewRemote(client)
	if err := fresh.Refresh(ctx); err != nil || !fresh.Has(hub.srv.URL) {
		t.Fatalf("Refresh: %v, has %v", err, fresh.Has(hub.srv.URL))
	}
	if err := remote.Forget(ctx, hub.srv.URL); err != nil || remote.Has(hub.srv.URL) || keeper.Has(hub.srv.URL) {
		t.Fatalf("Forget: %v", err)
	}
}
