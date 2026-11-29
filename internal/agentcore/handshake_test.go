package agentcore

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ourchive/ourchive/internal/tunnel"
)

func TestAgentPicksHandshake2OnlyWhenOffered(t *testing.T) {
	health := `{"hub_id":"abc"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(health))
	}))
	defer srv.Close()
	if id := handshakeHubID(context.Background(), srv.URL); id != "" {
		t.Fatalf("an older hub got handshake 2 (%q)", id)
	}
	health = `{"hub_id":"abc","agent_handshake":2}`
	if id := handshakeHubID(context.Background(), srv.URL); id != "abc" {
		t.Fatalf("handshakeHubID = %q", id)
	}

	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	u, h, err := buildTunnelRequest("https://hub.example", "abc", "node-1", priv)
	if err != nil {
		t.Fatal(err)
	}
	if u != "wss://hub.example/api/agent/tunnel" || strings.Contains(u, "sig") {
		t.Fatalf("tunnel URL carries more than it should: %s", u)
	}
	if h.Get(tunnel.HeaderSig) == "" || len(h.Get(tunnel.HeaderNonce)) < 16 || h.Get(tunnel.HeaderNode) != "node-1" {
		t.Fatalf("headers: %v", h)
	}
	_, h2, _ := buildTunnelRequest("https://hub.example", "abc", "node-1", priv)
	if h2.Get(tunnel.HeaderSig) == h.Get(tunnel.HeaderSig) {
		t.Fatal("two attempts signed the same handshake")
	}
}
