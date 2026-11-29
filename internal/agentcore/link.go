package agentcore

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ourchive/ourchive/internal/identity"
)

// CertifyFunc issues a host-only (server) certificate for a machine's own key on one hub. The
// desktop app's identity does this; `ourchive-agent pair` gets one through a pairing code.
type CertifyFunc func(ctx context.Context, hubID string, pub ed25519.PublicKey, name string) (identity.Signed, error)

// LinkOptions are the inputs to LinkHost.
type LinkOptions struct {
	// ConfigPath is the machine's per-hub config (from Enroll).
	ConfigPath string
	Certify    CertifyFunc
	HTTPClient *http.Client
}

// LinkHost moves a token-enrolled machine onto key sign-in (design §10 phase 5, "migrating
// token-enrolled hosts"). Its existing key is certified as one of the owner's server devices, and
// the hub links the node to that device. Removing the device from the owner's device list then
// shuts the machine out, like a paired server. Nothing is re-keyed, so the running connection,
// folders, shares and settings all stay. Calling it again is harmless.
//
// It returns linked=false without doing anything when this key was linked before. That also
// keeps a host its owner removed from their devices from being certified again behind their back;
// reconnecting the machine gives it a new key, which can be linked again.
func LinkHost(ctx context.Context, opts LinkOptions) (linked bool, err error) {
	if opts.Certify == nil {
		return false, errors.New("no way to certify this machine")
	}
	cfg, err := LoadConfig(opts.ConfigPath)
	if err != nil {
		return false, err
	}
	priv, pub, err := configKeys(cfg)
	if err != nil {
		return false, err
	}
	if linkedBefore(opts.ConfigPath, pub) {
		return false, nil
	}
	hubURL, err := checkedHubURL(cfg.HubURL)
	if err != nil {
		return false, err
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	hubID, err := hubIDOf(ctx, client, hubURL)
	if err != nil {
		return false, err
	}
	cert, err := opts.Certify(ctx, hubID, pub, cfg.DisplayName)
	if err != nil {
		return false, fmt.Errorf("certify this machine: %w", err)
	}
	if err := linkNode(ctx, client, hubURL, hubID, cfg.NodeID, priv, cert); err != nil {
		return false, err
	}
	rememberLinked(opts.ConfigPath, pub)
	return true, nil
}

// The ".linked" file next to a hub config holds the key that was moved onto key sign-in. The
// config itself can't hold it: the agent rewrites the config from memory on every settings push.
func linkedPath(cfgPath string) string { return cfgPath + ".linked" }

func linkedBefore(cfgPath string, pub ed25519.PublicKey) bool {
	b, err := os.ReadFile(linkedPath(cfgPath))
	return err == nil && strings.TrimSpace(string(b)) == base64.StdEncoding.EncodeToString(pub)
}

func rememberLinked(cfgPath string, pub ed25519.PublicKey) {
	if err := os.WriteFile(linkedPath(cfgPath), []byte(base64.StdEncoding.EncodeToString(pub)+"\n"), 0o600); err != nil {
		log.Printf("could not record the key sign-in link in %s: %v", linkedPath(cfgPath), err)
	}
}

// linkNode asks the hub to link nodeID to the server device cert describes, signed by the node's
// own key (which is the certified key).
func linkNode(ctx context.Context, client *http.Client, hubURL, hubID, nodeID string, priv ed25519.PrivateKey, cert identity.Signed) error {
	ts := time.Now().Unix()
	body := map[string]any{
		"node_id": nodeID,
		"server": map[string]any{
			"cert": cert,
			"ts":   ts,
			"sig":  identity.SignAction(priv, identity.ActionNodeLink, hubID, nodeID, strconv.FormatInt(ts, 10)),
		},
	}
	if err := hubJSON(ctx, client, http.MethodPost, hubURL+"/api/agent/link-device", body, nil, http.StatusOK); err != nil {
		return fmt.Errorf("link this machine to its key: %w", err)
	}
	return nil
}

// configKeys decodes the machine's key pair from its config.
func configKeys(cfg *AgentConfig) (ed25519.PrivateKey, ed25519.PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(cfg.PrivateKey)
	if err != nil || len(raw) != ed25519.PrivateKeySize {
		return nil, nil, errors.New("this machine's config has no usable key")
	}
	priv := ed25519.PrivateKey(raw)
	return priv, priv.Public().(ed25519.PublicKey), nil
}

// hubIDOf reads the hub's identity ID from /api/health.
func hubIDOf(ctx context.Context, client *http.Client, hubURL string) (string, error) {
	var health struct {
		HubID string `json:"hub_id"`
	}
	if err := hubJSON(ctx, client, http.MethodGet, hubURL+"/api/health", nil, &health, http.StatusOK); err != nil {
		return "", fmt.Errorf("check hub: %w", err)
	}
	if health.HubID == "" {
		return "", errors.New("this hub doesn't support key sign-in for machines yet; update it")
	}
	return health.HubID, nil
}
