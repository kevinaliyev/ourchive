package tunnel

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"

	"github.com/ourchive/ourchive/internal/auth"
	"github.com/ourchive/ourchive/internal/db"
	"github.com/ourchive/ourchive/pkg/protocol"
)

// TestRevokedDeviceLosesItsLiveTunnel: a machine linked to a device is dropped as soon as the
// device is revoked (RecheckDevices), its reconnect is refused for good, and a check that fails
// for another reason is only temporary.
func TestRevokedDeviceLosesItsLiveTunnel(t *testing.T) {
	ctx := context.Background()
	store, err := db.OpenSQLite(ctx, filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	authSvc := auth.NewService(store)
	owner, err := authSvc.SetupHostAdmin(ctx, "ru@ourchive.local", "ru", "Ru", "supersecret99")
	if err != nil {
		t.Fatal(err)
	}
	broker := NewBroker(store)
	var state atomic.Value // "ok", "revoked" or "broken"
	state.Store("ok")
	broker.DeviceCheck = func(ctx context.Context, deviceID string) error {
		switch state.Load().(string) {
		case "revoked":
			return ErrDeviceRevoked
		case "broken":
			return errors.New("database is locked")
		}
		return nil
	}

	tok, _, err := broker.CreateEnrollToken(ctx, owner.ID, "nas")
	if err != nil {
		t.Fatal(err)
	}
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	res, err := broker.EnrollNode(ctx, protocol.EnrollRequest{Token: tok, PublicKey: base64.StdEncoding.EncodeToString(pub)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB.ExecContext(ctx, `UPDATE nodes SET device_id = 'dev-1' WHERE id = ?`, res.NodeID); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(broker.HandleAgentTunnel))
	defer srv.Close()
	dial := func() (*websocket.Conn, int, string) {
		ts := time.Now().Unix()
		u := strings.Replace(srv.URL, "http://", "ws://", 1) + fmt.Sprintf("?node_id=%s&ts=%d&sig=%s", res.NodeID, ts, SignHandshake(res.NodeID, ts, priv))
		dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		ws, resp, err := websocket.Dial(dctx, u, nil)
		if err == nil {
			return ws, http.StatusSwitchingProtocols, ""
		}
		if resp == nil {
			t.Fatalf("dial: %v", err)
		}
		b, _ := io.ReadAll(resp.Body)
		return nil, resp.StatusCode, strings.TrimSpace(string(b))
	}

	ws, code, _ := dial()
	if code != http.StatusSwitchingProtocols {
		t.Fatalf("active device: HTTP %d", code)
	}
	connCtx, cancelConn := context.WithCancel(ctx)
	defer cancelConn()
	ycfg := yamux.DefaultConfig()
	ycfg.LogOutput = io.Discard
	sess, err := yamux.Client(websocket.NetConn(connCtx, ws, websocket.MessageBinary), ycfg)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	ctrl, err := sess.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer ctrl.Close()
	waitFor := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	waitFor("the tunnel to register", func() bool { _, err := broker.HTTPClientForNode(res.NodeID); return err == nil })

	// A recheck while the device is still fine leaves the tunnel alone.
	broker.RecheckDevices(ctx, owner.ID)
	if _, err := broker.HTTPClientForNode(res.NodeID); err != nil {
		t.Fatal("an active device's tunnel was closed")
	}

	state.Store("revoked")
	broker.RecheckDevices(ctx, owner.ID)
	select {
	case <-sess.CloseChan():
	case <-time.After(5 * time.Second):
		t.Fatal("the revoked device's tunnel stayed open")
	}
	waitFor("the hub to forget the tunnel", func() bool { _, err := broker.HTTPClientForNode(res.NodeID); return err != nil })
	if _, code, body := dial(); code != http.StatusUnauthorized || body != "device revoked" {
		t.Fatalf("reconnect after revoke: %d %q", code, body)
	}

	// A check that fails for another reason isn't final.
	state.Store("broken")
	if _, code, _ := dial(); code != http.StatusServiceUnavailable {
		t.Fatalf("failed device check: HTTP %d, want 503", code)
	}
}
