// Package agentcore is the contributor agent's engine: per-hub enrollment and configuration,
// the outbound WSS+yamux tunnel, and a Runner that keeps every enrolled hub connected while
// publishing its state. It never touches stdin, stdout or os.Exit, so the same engine runs
// inside the headless CLI (cmd/agent) and the desktop client.
package agentcore

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/ourchive/ourchive/internal/securestore"
	"github.com/ourchive/ourchive/pkg/protocol"
)

// AgentConfig is persisted locally per Hub under $HOME/.config/ourchive/hubs/<hub>.json.
type AgentConfig struct {
	HubURL      string `json:"hub_url"`
	NodeID      string `json:"node_id"`
	DisplayName string `json:"display_name"`
	PublicKey   string `json:"public_key"`
	// PrivateKey is the node key, base64. In memory it is always the plain key. On disk it is
	// empty where the OS has a secure store: SaveConfig seals it into PrivateKeySealed (audit L7).
	PrivateKey string `json:"private_key,omitempty"`
	// PrivateKeySealed is the node key sealed with the OS secure store (DPAPI for this Windows
	// user), base64. LoadConfig opens it into PrivateKey.
	PrivateKeySealed  string                 `json:"private_key_sealed,omitempty"`
	AllowedBaseDirs   []string               `json:"allowed_base_dirs,omitempty"`
	ReadOnly          bool                   `json:"read_only,omitempty"`
	Paused            bool                   `json:"paused"`
	UploadCapMbps     int                    `json:"upload_cap_mbps"`
	AllowGroupCompute bool                   `json:"allow_group_compute"`
	Mounts            []protocol.FolderMount `json:"mounts,omitempty"`
}

// ConfigDir returns $HOME/.config/ourchive, the root shared by the agent and the desktop client.
func ConfigDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(".config", "ourchive")
	}
	return filepath.Join(home, ".config", "ourchive")
}

// HubsDir returns the directory holding one config file per enrolled hub.
func HubsDir() string {
	return filepath.Join(ConfigDir(), "hubs")
}

// HubSlug turns a hub URL into a stable file-name-safe identifier (its host, lowercased).
func HubSlug(hubURL string) string {
	u, err := url.Parse(strings.TrimSpace(hubURL))
	raw := hubURL
	if err == nil && u.Host != "" {
		raw = u.Host
	}
	var b strings.Builder
	for _, r := range strings.ToLower(raw) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	s := strings.Trim(b.String(), "-.")
	if s == "" {
		return "default"
	}
	return s
}

// DefaultHubConfigPath returns where the config for hubURL lives by default.
func DefaultHubConfigPath(hubURL string) string {
	return filepath.Join(HubsDir(), HubSlug(hubURL)+".json")
}

// DiscoverHubConfigs lists every *.json config in HubsDir.
func DiscoverHubConfigs() []string {
	dir := HubsDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	paths := []string{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".json") {
			continue
		}
		paths = append(paths, filepath.Join(dir, e.Name()))
	}
	return paths
}

// SaveConfig writes cfg to path with owner-only permissions. The node key is sealed with the OS
// secure store where there is one, and written as is (owner-only) elsewhere.
func SaveConfig(path string, cfg *AgentConfig) error {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	out := *cfg
	out.PrivateKeySealed = ""
	if securestore.Available() && out.PrivateKey != "" {
		sealed, err := securestore.Seal([]byte(out.PrivateKey))
		if err != nil {
			return fmt.Errorf("seal the agent key: %w", err)
		}
		out.PrivateKey, out.PrivateKeySealed = "", base64.StdEncoding.EncodeToString(sealed)
	}
	data, err := json.MarshalIndent(&out, "", "  ")
	if err != nil {
		return err
	}
	return securestore.WriteFileAtomic(path, data)
}

// LoadConfig reads one hub config file, opening a sealed node key.
func LoadConfig(path string) (*AgentConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg AgentConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, err
	}
	if cfg.PrivateKeySealed != "" {
		raw, err := base64.StdEncoding.DecodeString(cfg.PrivateKeySealed)
		if err == nil {
			var plain []byte
			if plain, err = securestore.Open(raw); err == nil {
				cfg.PrivateKey = string(plain)
				clear(plain)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("%s: the agent key can't be opened (%v); connect this machine again", filepath.Base(path), err)
		}
		cfg.PrivateKeySealed = ""
	}
	return &cfg, nil
}

// SealKeyOnDisk rewrites a config whose node key is still in the clear with the key sealed,
// where the OS has a secure store. Configs written before the store was used move over the first
// time the engine loads them.
func SealKeyOnDisk(path string, cfg *AgentConfig) {
	if !securestore.Available() || cfg.PrivateKey == "" {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var onDisk struct {
		PrivateKey string `json:"private_key"`
	}
	if json.Unmarshal(data, &onDisk) != nil || onDisk.PrivateKey == "" {
		return
	}
	if err := SaveConfig(path, cfg); err != nil {
		log.Printf("sealing the agent key in %s: %v", filepath.Base(path), err)
		return
	}
	log.Printf("sealed the agent key in %s with the OS secure store", filepath.Base(path))
}

// NormalizeHubURL trims whitespace and trailing slashes so the same hub always maps to one key.
func NormalizeHubURL(hubURL string) string {
	return strings.TrimRight(strings.TrimSpace(hubURL), "/")
}
