package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ourchive/ourchive/internal/agentcore"
	"github.com/ourchive/ourchive/internal/auth"
	"github.com/ourchive/ourchive/internal/clientidentity"
	"github.com/ourchive/ourchive/internal/identity"
	"github.com/ourchive/ourchive/internal/tunnel"
)

// tunnelAnswer tries the agent tunnel handshake with a machine's config and returns the hub's
// status and body. Anything but 401 means the key was accepted (the test client never upgrades).
func tunnelAnswer(t *testing.T, hubURL, cfgPath string) (int, string) {
	t.Helper()
	cfg, err := agentcore.LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.StdEncoding.DecodeString(cfg.PrivateKey)
	ts := time.Now().Unix()
	q := url.Values{"node_id": {cfg.NodeID}, "ts": {strconv.FormatInt(ts, 10)}, "sig": {tunnel.SignHandshake(cfg.NodeID, ts, ed25519.PrivateKey(raw))}}
	resp, err := http.Get(hubURL + "/api/agent/tunnel?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(b))
}

// TestTokenHostsMoveToKeySignIn: machines enrolled with a token move onto key sign-in without a
// new key or losing their folders, both from the app (LinkHost) and with `ourchive-agent pair`.
// Removing the host from the owner's devices shuts it out and is never undone behind their back;
// reconnecting the machine (a new key) can be linked again.
func TestTokenHostsMoveToKeySignIn(t *testing.T) {
	ctx := context.Background()
	app, h := setupTestHub(t)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	admin, err := app.authSvc.SetupHostAdmin(ctx, "admin@example.com", "", "Admin", "password1234")
	if err != nil {
		t.Fatal(err)
	}
	inv, err := app.authSvc.CreateInviteKey(ctx, admin, auth.CreateInviteRequest{Role: auth.RoleMember, MaxUses: 1}, false)
	if err != nil {
		t.Fatal(err)
	}
	m, err := clientidentity.New(clientidentity.Options{Dir: t.TempDir(), DeviceName: "laptop", KDF: &identity.KDFParams{Memory: 64, Time: 1, Threads: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Create(clientidentity.CreateOptions{Profile: identity.Profile{DisplayName: "Ada", Email: "ada@example.com"}, Password: "correct horse battery staple"}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	sess, err := m.Join(ctx, clientidentity.JoinOptions{HubURL: srv.URL, Invite: inv.Code})
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	var userID string
	if err := app.store.DB.QueryRowContext(ctx, `SELECT id FROM users WHERE email = 'ada@example.com'`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	enroll := func(name, cfgPath, replace string) *agentcore.EnrollResult {
		t.Helper()
		var tok string
		var err error
		if replace != "" {
			tok, _, _, err = app.broker.CreateReconnectToken(ctx, userID, name, replace)
		} else {
			tok, _, err = app.broker.CreateEnrollToken(ctx, userID, name)
		}
		if err != nil {
			t.Fatal(err)
		}
		res, err := agentcore.Enroll(ctx, agentcore.EnrollOptions{HubURL: srv.URL, Token: tok, Name: name, ConfigPath: cfgPath})
		if err != nil {
			t.Fatalf("Enroll %s: %v", name, err)
		}
		return res
	}
	deviceOf := func(nodeID string) string {
		var d string
		if err := app.store.DB.QueryRowContext(ctx, `SELECT COALESCE(device_id, '') FROM nodes WHERE id = ?`, nodeID).Scan(&d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	link := func(cfgPath string) bool {
		t.Helper()
		linked, err := agentcore.LinkHost(ctx, agentcore.LinkOptions{ConfigPath: cfgPath, Certify: m.CertifyHost})
		if err != nil {
			t.Fatalf("LinkHost: %v", err)
		}
		return linked
	}

	// The app's own machine, enrolled with a token, then linked by the app.
	songbird := filepath.Join(dir, "songbird.json")
	first := enroll("songbird", songbird, "")
	if deviceOf(first.NodeID) != "" {
		t.Fatal("a token-enrolled machine starts without a device")
	}
	if !link(songbird) || deviceOf(first.NodeID) == "" {
		t.Fatal("LinkHost didn't link the machine")
	}
	if link(songbird) {
		t.Fatal("linking the same key twice should do nothing")
	}
	if code, body := tunnelAnswer(t, srv.URL, songbird); code == http.StatusUnauthorized {
		t.Fatalf("tunnel refused the linked machine: %s", body)
	}
	devs, err := m.Devices(ctx, sess.HubID)
	if err != nil {
		t.Fatal(err)
	}
	var host *clientidentity.DeviceView
	for i := range devs {
		if devs[i].Kind == "server" && devs[i].Name == "songbird" {
			host = &devs[i]
		}
	}
	if host == nil {
		t.Fatalf("the linked host isn't in the device list: %+v", devs)
	}

	// Removing it shuts it out, and the app's next unlock doesn't quietly re-certify it.
	if err := m.RemoveDevice(ctx, sess.HubID, host.Pubkey); err != nil {
		t.Fatal(err)
	}
	if code, body := tunnelAnswer(t, srv.URL, songbird); code != http.StatusUnauthorized || body != "device revoked" {
		t.Fatalf("after removing the host: %d %q", code, body)
	}
	if link(songbird) {
		t.Fatal("a removed host was certified again")
	}
	if devs, _ := m.Devices(ctx, sess.HubID); len(devs) != 1 {
		t.Fatalf("devices after removal: %+v", devs)
	}

	// Reconnecting with a token gives a new key, clears the link, and can be linked again.
	again := enroll("songbird", songbird, first.NodeID)
	if again.NodeID != first.NodeID || deviceOf(first.NodeID) != "" {
		t.Fatalf("reconnect: node %s device %q", again.NodeID, deviceOf(first.NodeID))
	}
	if code, body := tunnelAnswer(t, srv.URL, songbird); code == http.StatusUnauthorized {
		t.Fatalf("tunnel refused the reconnected machine: %s", body)
	}
	if !link(songbird) {
		t.Fatal("the reconnected machine's new key should link")
	}

	// A server enrolled with a token moves over with `ourchive-agent pair`, keeping its machine.
	nas := filepath.Join(dir, "nas.json")
	nasNode := enroll("nas", nas, "")
	codes := make(chan string, 1)
	done := make(chan *agentcore.EnrollResult, 1)
	errs := make(chan error, 1)
	pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	go func() {
		res, err := agentcore.Pair(pctx, agentcore.PairOptions{
			HubURL: srv.URL, ConfigPath: nas, SecretPath: filepath.Join(dir, "server.secret"), PollEvery: 20 * time.Millisecond,
			OnCode: func(code, _ string, _ time.Time) { codes <- code },
		})
		if err != nil {
			errs <- err
			return
		}
		done <- res
	}()
	select {
	case code := <-codes:
		if _, err := m.PairServer(ctx, sess.HubID, code, sess.Token); err != nil {
			t.Fatalf("PairServer: %v", err)
		}
	case err := <-errs:
		t.Fatalf("Pair: %v", err)
	}
	var res *agentcore.EnrollResult
	select {
	case res = <-done:
	case err := <-errs:
		t.Fatalf("Pair: %v", err)
	}
	if !res.Linked || res.NodeID != nasNode.NodeID || deviceOf(nasNode.NodeID) == "" {
		t.Fatalf("pair on an enrolled machine: %+v, device %q", res, deviceOf(nasNode.NodeID))
	}
	if code, body := tunnelAnswer(t, srv.URL, nas); code == http.StatusUnauthorized {
		t.Fatalf("tunnel refused the migrated server: %s", body)
	}
}
