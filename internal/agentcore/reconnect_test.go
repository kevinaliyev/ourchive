package agentcore

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ourchive/ourchive/internal/agentstatus"
	"github.com/ourchive/ourchive/internal/auth"
	"github.com/ourchive/ourchive/internal/db"
	"github.com/ourchive/ourchive/internal/hubaddr"
	"github.com/ourchive/ourchive/internal/tunnel"
	"github.com/ourchive/ourchive/pkg/protocol"
)

// TestRunnerStopsWhenTheHubRefusesTheMachine reconnects a machine from a "second install",
// then checks that the first install stops at once with key_mismatch, and that the second one
// stops with unknown_node after the machine is deleted on the hub.
func TestRunnerStopsWhenTheHubRefusesTheMachine(t *testing.T) {
	ctx := context.Background()
	store, err := db.OpenSQLite(ctx, filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer store.Close()
	admin, err := auth.NewService(store).SetupHostAdmin(ctx, "ru@ourchive.local", "ru", "Ru", "supersecret99")
	if err != nil {
		t.Fatalf("SetupHostAdmin: %v", err)
	}
	broker := tunnel.NewBroker(store)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/agent/enroll", func(w http.ResponseWriter, r *http.Request) {
		var req protocol.EnrollRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		res, err := broker.EnrollNode(r.Context(), req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(res)
	})
	mux.HandleFunc("GET /api/agent/tunnel", broker.HandleAgentTunnel)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	dir := t.TempDir()
	token, _, err := broker.CreateEnrollToken(ctx, admin.ID, "songbird")
	if err != nil {
		t.Fatalf("CreateEnrollToken: %v", err)
	}
	first, err := Enroll(ctx, EnrollOptions{HubURL: srv.URL, Token: token, Name: "songbird", ConfigPath: filepath.Join(dir, "first.json")})
	if err != nil || first.Reconnected {
		t.Fatalf("Enroll: %+v, %v", first, err)
	}
	rtoken, _, _, err := broker.CreateReconnectToken(ctx, admin.ID, "", first.NodeID)
	if err != nil {
		t.Fatalf("CreateReconnectToken: %v", err)
	}
	second, err := Enroll(ctx, EnrollOptions{HubURL: srv.URL, Token: rtoken, Name: "songbird", ConfigPath: filepath.Join(dir, "second.json")})
	if err != nil || !second.Reconnected || second.NodeID != first.NodeID || second.DisplayName != "songbird" {
		t.Fatalf("reconnect Enroll: %+v, %v", second, err)
	}

	caps := protocol.ComputeCapabilities{}
	start := func(cfg string) (*Runner, func()) {
		r := New(Options{ConfigPaths: []string{cfg}, MaxRetries: 5, InitialBackoff: 5 * time.Millisecond, MaxBackoff: 10 * time.Millisecond, Compute: &caps})
		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { _ = r.Run(runCtx); close(done) }()
		return r, func() {
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("Run did not stop")
			}
		}
	}

	// The first install's key was replaced: one attempt, then it waits without retrying.
	oldRunner, stopOld := start(filepath.Join(dir, "first.json"))
	st := waitForState(t, oldRunner, srv.URL, agentstatus.StateFailed)
	if st.Rejected != agentstatus.RejectedKeyMismatch || st.Failures != 1 || !strings.Contains(st.LastError, "different key") {
		t.Fatalf("old install status %+v, want key_mismatch after one attempt", st)
	}
	stopOld()

	// The second install connects as the same node.
	newRunner, stopNew := start(filepath.Join(dir, "second.json"))
	defer stopNew()
	if st := waitForState(t, newRunner, srv.URL, agentstatus.StateConnected); st.NodeID != first.NodeID {
		t.Fatalf("connected as %q, want %q", st.NodeID, first.NodeID)
	}

	// Deleting the machine on the hub ends the tunnel; the next attempt is refused for good.
	if _, err := store.DB.ExecContext(ctx, `DELETE FROM nodes WHERE id = ?`, first.NodeID); err != nil {
		t.Fatalf("delete node: %v", err)
	}
	broker.DisconnectNode(first.NodeID)
	st = waitForState(t, newRunner, srv.URL, agentstatus.StateFailed)
	if st.Rejected != agentstatus.RejectedUnknownNode || !strings.Contains(st.LastError, "doesn't know this machine") {
		t.Fatalf("deleted machine status %+v, want unknown_node", st)
	}

	// Retry clears the reason while it tries again, and the refusal comes straight back.
	newRunner.Retry(srv.URL)
	st = waitForState(t, newRunner, srv.URL, agentstatus.StateFailed)
	if st.Rejected != agentstatus.RejectedUnknownNode {
		t.Fatalf("after retry: %+v", st)
	}
}

// TestDialErrorsNameTheHostNotTheSignedURL checks that a hub that never answers produces a short
// error without the signed tunnel URL.
func TestDialErrorsNameTheHostNotTheSignedURL(t *testing.T) {
	old := dialTimeout
	dialTimeout = 200 * time.Millisecond
	defer func() { dialTimeout = old }()

	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release // like a dev proxy that swallows WebSocket upgrades
	}))
	defer srv.Close()
	defer close(release)

	_, err := dialTunnel(context.Background(), srv.URL, strings.Replace(srv.URL, "http", "ws", 1)+"/api/agent/tunnel?node_id=n&ts=1&sig=SECRET", nil)
	if err == nil {
		t.Fatal("expected a dial error")
	}
	msg := err.Error()
	host := strings.TrimPrefix(srv.URL, "http://")
	if !strings.Contains(msg, "can't reach "+host) || !strings.Contains(msg, "no answer within") || strings.Contains(msg, "SECRET") {
		t.Fatalf("dial error %q: want the host and a timeout, without the signature", msg)
	}

	// A plain HTTP error is reported with its status and is retried as usual.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "handshake timestamp expired", http.StatusUnauthorized)
	}))
	defer srv2.Close()
	_, err = dialTunnel(context.Background(), srv2.URL, strings.Replace(srv2.URL, "http", "ws", 1)+"/?sig=SECRET", nil)
	if err == nil || !strings.Contains(err.Error(), "HTTP 401: handshake timestamp expired") || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("401 error = %v", err)
	}
	if _, ok := err.(*RejectedError); ok {
		t.Fatal("an expired timestamp must not stop retries")
	}
}

// TestEnrollRefusesPlainHTTPToOtherComputers checks the address rule before any network call.
func TestEnrollRefusesPlainHTTPToOtherComputers(t *testing.T) {
	_, err := Enroll(context.Background(), EnrollOptions{HubURL: "http://archive.example.com", Token: "oc_x", ConfigPath: filepath.Join(t.TempDir(), "x.json")})
	if !errors.Is(err, hubaddr.ErrInsecure) {
		t.Fatalf("Enroll over plain http to another computer: %v, want ErrInsecure", err)
	}
}
