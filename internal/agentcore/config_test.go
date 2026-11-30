package agentcore

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ourchive/ourchive/internal/securestore"
)

func testKeyConfig(t *testing.T) (*AgentConfig, string) {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	key := base64.StdEncoding.EncodeToString(priv)
	return &AgentConfig{
		HubURL:     "https://hub.example.com",
		NodeID:     "node-1",
		PublicKey:  base64.StdEncoding.EncodeToString(pub),
		PrivateKey: key,
	}, key
}

// The node key is sealed with the OS store on disk and plain in memory (audit L7).
func TestSaveConfigSealsTheNodeKey(t *testing.T) {
	cfg, key := testKeyConfig(t)
	path := filepath.Join(t.TempDir(), "hub.json")
	if err := SaveConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if securestore.Available() == strings.Contains(string(raw), key) {
		t.Fatalf("secure store %v, key in the clear %v:\n%s", securestore.Available(), strings.Contains(string(raw), key), raw)
	}
	if cfg.PrivateKey != key || cfg.PrivateKeySealed != "" {
		t.Fatal("SaveConfig changed the config in memory")
	}
	got, err := LoadConfig(path)
	if err != nil || got.PrivateKey != key || got.PrivateKeySealed != "" {
		t.Fatalf("LoadConfig = %+v, %v", got, err)
	}
}

// Configs written before the store was used keep loading, and move over on first load.
func TestPlainConfigsAreSealedOnLoad(t *testing.T) {
	cfg, key := testKeyConfig(t)
	path := filepath.Join(t.TempDir(), "hub.json")
	data, _ := json.Marshal(cfg)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadConfig(path)
	if err != nil || loaded.PrivateKey != key {
		t.Fatalf("plain config: %+v, %v", loaded, err)
	}
	SealKeyOnDisk(path, loaded)
	raw, _ := os.ReadFile(path)
	if securestore.Available() && strings.Contains(string(raw), key) {
		t.Fatal("the key is still in the clear after the first load")
	}
	if again, err := LoadConfig(path); err != nil || again.PrivateKey != key {
		t.Fatalf("after sealing: %+v, %v", again, err)
	}
}

func TestDamagedSealedKeySaysToReconnect(t *testing.T) {
	if !securestore.Available() {
		t.Skip("no secure store here")
	}
	path := filepath.Join(t.TempDir(), "hub.json")
	if err := os.WriteFile(path, []byte(`{"hub_url":"https://hub.example.com","private_key_sealed":"AAAA"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err == nil || !strings.Contains(err.Error(), "connect this machine again") {
		t.Fatalf("LoadConfig = %v", err)
	}
}
