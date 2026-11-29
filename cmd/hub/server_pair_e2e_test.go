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

// TestServerPairsWithoutAToken runs `ourchive-agent pair` end to end against a real hub: the
// server shows a code, the app approves it, and the server becomes one of the owner's machines
// with no enrollment token. Pairing again keeps the same machine, and revoking the server's device
// shuts it out of the tunnel.
func TestServerPairsWithoutAToken(t *testing.T) {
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

	serverDir := t.TempDir()
	cfgPath := filepath.Join(serverDir, "hub.json")
	pair := func() *agentcore.EnrollResult {
		t.Helper()
		codes := make(chan [2]string, 1)
		type result struct {
			res *agentcore.EnrollResult
			err error
		}
		done := make(chan result, 1)
		pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		go func() {
			res, err := agentcore.Pair(pctx, agentcore.PairOptions{
				HubURL:     srv.URL,
				Name:       "nas",
				ConfigPath: cfgPath,
				SecretPath: filepath.Join(serverDir, "server.secret"),
				PollEvery:  20 * time.Millisecond,
				OnCode:     func(code, fp string, _ time.Time) { codes <- [2]string{code, fp} },
			})
			done <- result{res, err}
		}()
		var got [2]string
		select {
		case got = <-codes:
		case r := <-done:
			t.Fatalf("Pair ended before showing a code: %v", r.err)
		}
		// The app shows the same fingerprint the server printed, then approves.
		p, err := m.LookupServer(ctx, sess.HubID, got[0], sess.Token)
		if err != nil || p.Name != "nas" || identity.Fingerprint(p.DevicePubkey) != got[1] {
			t.Fatalf("LookupServer: %+v, %v (server shows %s)", p, err, got[1])
		}
		if _, err := m.PairServer(ctx, sess.HubID, got[0], sess.Token); err != nil {
			t.Fatalf("PairServer: %v", err)
		}
		r := <-done
		if r.err != nil {
			t.Fatalf("Pair: %v", r.err)
		}
		return r.res
	}

	first := pair()
	if first.Reconnected || first.NodeID == "" || first.DisplayName != "nas" {
		t.Fatalf("first pairing: %+v", first)
	}
	var ownerID, deviceID string
	if err := app.store.DB.QueryRowContext(ctx, `SELECT owner_id, COALESCE(device_id, '') FROM nodes WHERE id = ?`, first.NodeID).Scan(&ownerID, &deviceID); err != nil || deviceID == "" {
		t.Fatalf("node row: owner %q device %q, %v", ownerID, deviceID, err)
	}

	// The tunnel accepts the server's key until its device is revoked.
	cfg, err := agentcore.LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	tunnelAuth := func() (int, string) {
		raw, _ := base64.StdEncoding.DecodeString(cfg.PrivateKey)
		ts := time.Now().Unix()
		q := url.Values{"node_id": {cfg.NodeID}, "ts": {strconv.FormatInt(ts, 10)}, "sig": {tunnel.SignHandshake(cfg.NodeID, ts, ed25519.PrivateKey(raw))}}
		resp, err := http.Get(srv.URL + "/api/agent/tunnel?" + q.Encode())
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, strings.TrimSpace(string(b))
	}
	if code, body := tunnelAuth(); code == http.StatusUnauthorized {
		t.Fatalf("tunnel refused a paired server: %d %s", code, body)
	}

	// Pairing the same server again keeps its machine.
	second := pair()
	if !second.Reconnected || second.NodeID != first.NodeID {
		t.Fatalf("second pairing: %+v, want the same machine %s", second, first.NodeID)
	}

	// The app's Devices list shows itself and the server; removing the server drops it from the
	// device list, and the tunnel refuses it from then on. The app can't remove itself.
	devs, err := m.Devices(ctx, sess.HubID)
	if err != nil || len(devs) != 2 {
		t.Fatalf("Devices: %+v, %v", devs, err)
	}
	var self, nas clientidentity.DeviceView
	for _, d := range devs {
		if d.This {
			self = d
		} else {
			nas = d
		}
	}
	if self.Kind != "device" || nas.Kind != "server" || nas.Name != "nas" || nas.Fingerprint == "" {
		t.Fatalf("device views: self %+v, nas %+v", self, nas)
	}
	if err := m.RemoveDevice(ctx, sess.HubID, self.Pubkey); err != clientidentity.ErrRemoveThisDevice {
		t.Fatalf("removing this device: %v", err)
	}
	if err := m.RemoveDevice(ctx, sess.HubID, nas.Pubkey); err != nil {
		t.Fatalf("RemoveDevice: %v", err)
	}
	if code, body := tunnelAuth(); code != http.StatusUnauthorized || body != "device revoked" {
		t.Fatalf("tunnel after removing the server: %d %q, want 401 device revoked", code, body)
	}
	if devs, _ := m.Devices(ctx, sess.HubID); len(devs) != 1 || !devs[0].This {
		t.Fatalf("devices after removing: %+v", devs)
	}
	// The app's own device still signs in.
	if _, err := m.SignIn(ctx, srv.URL); err != nil {
		t.Fatalf("SignIn: %v", err)
	}
}
