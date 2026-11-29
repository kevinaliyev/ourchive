package tunnel

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/ourchive/ourchive/internal/auth"
	"github.com/ourchive/ourchive/internal/db"
	"github.com/ourchive/ourchive/pkg/protocol"
)

// TestHandshake2: the header handshake is accepted, each signature works once, and a signature
// made for another hub is refused.
func TestHandshake2(t *testing.T) {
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
	tok, _, _ := broker.CreateEnrollToken(ctx, owner.ID, "nas")
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	res, err := broker.EnrollNode(ctx, protocol.EnrollRequest{Token: tok, PublicKey: base64.StdEncoding.EncodeToString(pub)})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(broker.HandleAgentTunnel))
	defer srv.Close()
	wsURL := strings.Replace(srv.URL, "http://", "ws://", 1)

	headers := func(hubID, nonce string) http.Header {
		ts := time.Now().Unix()
		h := http.Header{}
		h.Set(HeaderNode, res.NodeID)
		h.Set(HeaderTS, strconv.FormatInt(ts, 10))
		h.Set(HeaderNonce, nonce)
		h.Set(HeaderSig, SignHandshake2(hubID, res.NodeID, nonce, ts, priv))
		return h
	}
	dial := func(h http.Header) (int, string) {
		dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		ws, resp, err := websocket.Dial(dctx, wsURL, &websocket.DialOptions{HTTPHeader: h})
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

	if code, _ := dial(headers("hub-a", "nonce-0123456789ab")); code != http.StatusBadRequest {
		t.Fatalf("handshake 2 on a hub without an ID: %d", code)
	}
	broker.HubID = "hub-a"
	h := headers("hub-a", "nonce-0123456789ab")
	if code, body := dial(h); code != http.StatusSwitchingProtocols {
		t.Fatalf("handshake 2: %d %s", code, body)
	}
	if code, _ := dial(h); code != http.StatusConflict {
		t.Fatalf("replayed handshake 2: %d, want 409", code)
	}
	if code, _ := dial(headers("hub-a", "nonce-another-one!!")); code != http.StatusSwitchingProtocols {
		t.Fatalf("a new attempt in the same second: %d", code)
	}
	if code, body := dial(headers("hub-b", "nonce-for-other-hub")); code != http.StatusUnauthorized || body != "invalid signature" {
		t.Fatalf("signature for another hub: %d %q", code, body)
	}
}
