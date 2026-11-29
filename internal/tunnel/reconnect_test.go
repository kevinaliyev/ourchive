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
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/ourchive/ourchive/internal/auth"
	"github.com/ourchive/ourchive/internal/db"
	"github.com/ourchive/ourchive/pkg/protocol"
)

// TestReconnectTokenRekeysExistingNode covers reconnecting a machine: the node keeps its ID,
// folders and settings, only its owner can do it, and the old key stops working.
func TestReconnectTokenRekeysExistingNode(t *testing.T) {
	ctx := context.Background()
	store, err := db.OpenSQLite(ctx, filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer store.Close()
	authSvc := auth.NewService(store)
	owner, err := authSvc.SetupHostAdmin(ctx, "ru@ourchive.local", "ru", "Ru", "supersecret99")
	if err != nil {
		t.Fatalf("SetupHostAdmin: %v", err)
	}
	other, err := authSvc.CreateUser(ctx, "other@ourchive.local", "Other", "otherpass99", auth.RoleMember)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	broker := NewBroker(store)

	enroll := func(tok, name, osName string) (*protocol.EnrollResponse, ed25519.PrivateKey) {
		t.Helper()
		pub, priv, _ := ed25519.GenerateKey(rand.Reader)
		res, err := broker.EnrollNode(ctx, protocol.EnrollRequest{
			Token: tok, DisplayName: name, PublicKey: base64.StdEncoding.EncodeToString(pub), OS: osName, Arch: "amd64",
		})
		if err != nil {
			t.Fatalf("EnrollNode: %v", err)
		}
		return res, priv
	}

	tok, _, err := broker.CreateEnrollToken(ctx, owner.ID, "songbird")
	if err != nil {
		t.Fatalf("CreateEnrollToken: %v", err)
	}
	first, oldPriv := enroll(tok, "songbird", "windows")
	if first.Reconnected {
		t.Fatal("a plain enrollment must not report reconnected")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := store.DB.ExecContext(ctx, `INSERT INTO mounts (id, node_id, name, local_path, enabled, created_at) VALUES ('m1', ?, 'Clips', 'C:\Clips', 1, ?)`, first.NodeID, now); err != nil {
		t.Fatalf("insert mount: %v", err)
	}
	if _, err := store.DB.ExecContext(ctx, `UPDATE nodes SET upload_cap_mbps = 25 WHERE id = ?`, first.NodeID); err != nil {
		t.Fatalf("set cap: %v", err)
	}

	// Only the owner can reconnect a machine, and only one that exists.
	if _, _, _, err := broker.CreateReconnectToken(ctx, other.ID, "", first.NodeID); !errors.Is(err, ErrNodeNotFound) {
		t.Fatalf("another member's reconnect token: err = %v, want ErrNodeNotFound", err)
	}
	if _, _, _, err := broker.CreateReconnectToken(ctx, owner.ID, "", "no-such-node"); !errors.Is(err, ErrNodeNotFound) {
		t.Fatalf("unknown node reconnect token: err = %v, want ErrNodeNotFound", err)
	}

	rtok, _, current, err := broker.CreateReconnectToken(ctx, owner.ID, "", first.NodeID)
	if err != nil || current != "songbird" {
		t.Fatalf("CreateReconnectToken = %q, %v", current, err)
	}
	second, newPriv := enroll(rtok, "", "linux")
	if second.NodeID != first.NodeID || !second.Reconnected || second.DisplayName != "songbird" {
		t.Fatalf("reconnect enrolled %+v, want node %s reconnected as songbird", second, first.NodeID)
	}

	var nodes, mounts, capMbps int
	var osName string
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM nodes`).Scan(&nodes)
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM mounts WHERE node_id = ?`, first.NodeID).Scan(&mounts)
	_ = store.DB.QueryRowContext(ctx, `SELECT upload_cap_mbps, os FROM nodes WHERE id = ?`, first.NodeID).Scan(&capMbps, &osName)
	if nodes != 1 || mounts != 1 || capMbps != 25 || osName != "linux" {
		t.Fatalf("after reconnect: nodes=%d mounts=%d cap=%d os=%q; want 1, 1, 25, linux", nodes, mounts, capMbps, osName)
	}

	// The tunnel accepts the new key and refuses the old one with the body agents look for.
	srv := httptest.NewServer(http.HandlerFunc(broker.HandleAgentTunnel))
	defer srv.Close()
	dial := func(nodeID string, priv ed25519.PrivateKey) (int, string) {
		t.Helper()
		ts := time.Now().Unix()
		u := strings.Replace(srv.URL, "http://", "ws://", 1) + fmt.Sprintf("?node_id=%s&ts=%d&sig=%s", nodeID, ts, SignHandshake(nodeID, ts, priv))
		dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		ws, resp, err := websocket.Dial(dctx, u, nil)
		if err == nil {
			_ = ws.Close(websocket.StatusNormalClosure, "")
			return http.StatusSwitchingProtocols, ""
		}
		if resp == nil {
			t.Fatalf("dial: %v", err)
		}
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, strings.TrimSpace(string(b))
	}
	if code, body := dial(first.NodeID, oldPriv); code != http.StatusUnauthorized || body != "invalid signature" {
		t.Fatalf("old key: %d %q, want 401 \"invalid signature\"", code, body)
	}
	if code, _ := dial(first.NodeID, newPriv); code != http.StatusSwitchingProtocols {
		t.Fatalf("new key: HTTP %d, want 101", code)
	}
	if code, body := dial("no-such-node", newPriv); code != http.StatusUnauthorized || body != "unknown node" {
		t.Fatalf("unknown node: %d %q, want 401 \"unknown node\"", code, body)
	}

	// A reconnect token for a machine deleted before it was used creates nothing.
	rtok2, _, _, err := broker.CreateReconnectToken(ctx, owner.ID, "", first.NodeID)
	if err != nil {
		t.Fatalf("CreateReconnectToken: %v", err)
	}
	if _, err := store.DB.ExecContext(ctx, `DELETE FROM nodes WHERE id = ?`, first.NodeID); err != nil {
		t.Fatalf("delete node: %v", err)
	}
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	if _, err := broker.EnrollNode(ctx, protocol.EnrollRequest{Token: rtok2, PublicKey: base64.StdEncoding.EncodeToString(pub)}); err == nil {
		t.Fatal("reconnecting a deleted machine must fail")
	}
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM nodes`).Scan(&nodes)
	if nodes != 0 {
		t.Fatalf("a failed reconnect created %d nodes", nodes)
	}
}
