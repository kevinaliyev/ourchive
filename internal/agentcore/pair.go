package agentcore

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/ourchive/ourchive/internal/compute"
	"github.com/ourchive/ourchive/internal/identity"
	"github.com/ourchive/ourchive/pkg/protocol"
)

// ServerSecretPath is where a server keeps its device secret. Its key for each hub is derived
// from it, so one server has a different, unlinkable key on every hub.
func ServerSecretPath() string { return filepath.Join(ConfigDir(), "server.secret") }

// PairOptions are the inputs to Pair.
type PairOptions struct {
	HubURL string
	// Name is the server's name as its owner will see it; empty means the hostname.
	Name       string
	ConfigPath string
	ReadOnly   bool
	AllowDirs  []string
	// SecretPath overrides ServerSecretPath (tests).
	SecretPath string
	HTTPClient *http.Client
	// PollEvery is how often to ask whether the owner approved; zero means 2 seconds.
	PollEvery time.Duration
	// OnCode is called once with the pairing code to show, the key's fingerprint and when the
	// code expires.
	OnCode func(code, fingerprint string, expires time.Time)
}

// ErrPairingExpired means nobody approved the code in time.
var ErrPairingExpired = errors.New("the pairing code expired before it was approved")

// Pair adds this computer to a hub as a paired server (design §9 "Add a server"), without an
// enrollment token:
//
//  1. derive this server's key for the hub and ask the hub for a pairing code;
//  2. wait while the owner enters the code in the Ourchive app and approves it;
//  3. collect the server certificate the app issued;
//  4. add this server as one of the owner's machines with that certificate.
//
// It writes the same per-hub config as Enroll, so `ourchive-agent run` connects afterwards.
func Pair(ctx context.Context, opts PairOptions) (*EnrollResult, error) {
	hubURL, err := checkedHubURL(opts.HubURL)
	if err != nil {
		return nil, err
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	name := strings.TrimSpace(opts.Name)
	if name == "" {
		name, _ = os.Hostname()
	}
	cfgPath := strings.TrimSpace(opts.ConfigPath)
	if cfgPath == "" {
		cfgPath = DefaultHubConfigPath(hubURL)
	}

	hubID, err := hubIDOf(ctx, client, hubURL)
	if err != nil {
		return nil, err
	}

	// Already enrolled with a token? Then pairing certifies the key this machine already uses
	// and links its existing machine, keeping its folders: it moves onto key sign-in.
	var existing *AgentConfig
	var key ed25519.PrivateKey
	if cfg, err := LoadConfig(cfgPath); err == nil && cfg.NodeID != "" && NormalizeHubURL(cfg.HubURL) == hubURL {
		if k, _, err := configKeys(cfg); err == nil {
			existing, key = cfg, k
			if strings.TrimSpace(opts.Name) == "" && cfg.DisplayName != "" {
				name = cfg.DisplayName
			}
		}
	}
	if key == nil {
		secretPath := opts.SecretPath
		if secretPath == "" {
			secretPath = ServerSecretPath()
		}
		secret, err := loadOrCreateServerSecret(secretPath)
		if err != nil {
			return nil, err
		}
		if key, err = secret.DeviceKey(hubID); err != nil {
			return nil, err
		}
	}
	pub := key.Public().(ed25519.PublicKey)

	var started struct {
		Code      string    `json:"code"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := hubJSON(ctx, client, http.MethodPost, hubURL+"/api/identity/pairing",
		map[string]any{"device_pubkey": pub, "name": name}, &started, http.StatusCreated); err != nil {
		return nil, fmt.Errorf("start pairing: %w", err)
	}
	if opts.OnCode != nil {
		opts.OnCode(started.Code, identity.Fingerprint(pub), started.ExpiresAt)
	}

	cert, err := collectCert(ctx, client, hubURL, hubID, started.Code, started.ExpiresAt, key, opts.PollEvery)
	if err != nil {
		return nil, err
	}

	if existing != nil {
		if err := linkNode(ctx, client, hubURL, hubID, existing.NodeID, key, cert); err != nil {
			return nil, err
		}
		rememberLinked(cfgPath, pub)
		return &EnrollResult{ConfigPath: cfgPath, HubURL: hubURL, NodeID: existing.NodeID, DisplayName: existing.DisplayName, Reconnected: true, Linked: true}, nil
	}

	ts := time.Now().Unix()
	body := struct {
		protocol.EnrollRequest
		Server struct {
			Cert identity.Signed `json:"cert"`
			TS   int64           `json:"ts"`
			Sig  []byte          `json:"sig"`
		} `json:"server"`
	}{EnrollRequest: protocol.EnrollRequest{
		DisplayName: name,
		PublicKey:   base64.StdEncoding.EncodeToString(pub),
		OS:          runtime.GOOS,
		Arch:        runtime.GOARCH,
		Compute:     compute.ProbeCompute(),
	}}
	body.Server.Cert = cert
	body.Server.TS = ts
	body.Server.Sig = identity.SignAction(key, identity.ActionNodeEnroll, hubID, strconv.FormatInt(ts, 10))
	return register(ctx, EnrollOptions{ReadOnly: opts.ReadOnly, AllowDirs: opts.AllowDirs, HTTPClient: client},
		hubURL, cfgPath, "/api/agent/enroll-server", body, pub, key)
}

// collectCert polls the hub until the owner approves the code, then returns the certificate.
func collectCert(ctx context.Context, client *http.Client, hubURL, hubID, code string, expires time.Time, key ed25519.PrivateKey, every time.Duration) (identity.Signed, error) {
	if every <= 0 {
		every = 2 * time.Second
	}
	norm := strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(code))
	for {
		ts := time.Now().Unix()
		req := map[string]any{"ts": ts, "sig": identity.SignAction(key, identity.ActionPairCollect, hubID, norm, strconv.FormatInt(ts, 10))}
		var out struct {
			Cert identity.Signed `json:"cert"`
		}
		status, err := hubCall(ctx, client, http.MethodPost, hubURL+"/api/identity/pairing/"+norm+"/collect", req, &out)
		switch {
		case err != nil && status == 0:
			// A network blip: keep waiting until the code expires.
		case err != nil:
			return identity.Signed{}, fmt.Errorf("collect certificate: %w", err)
		case status == http.StatusOK:
			return out.Cert, nil
		}
		if !expires.IsZero() && time.Now().After(expires) {
			return identity.Signed{}, ErrPairingExpired
		}
		select {
		case <-ctx.Done():
			return identity.Signed{}, ctx.Err()
		case <-time.After(every):
		}
	}
}

// loadOrCreateServerSecret reads this server's device secret, creating it (owner-only) once.
func loadOrCreateServerSecret(path string) (identity.DeviceSecret, error) {
	var s identity.DeviceSecret
	if raw, err := os.ReadFile(path); err == nil {
		b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
		if err != nil || len(b) != len(s) {
			return s, fmt.Errorf("server secret %s is damaged; move it aside to pair again as a new server", path)
		}
		copy(s[:], b)
		return s, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return s, err
	}
	s, err := identity.NewDeviceSecret()
	if err != nil {
		return s, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return s, err
	}
	if err := os.WriteFile(path, []byte(base64.StdEncoding.EncodeToString(s[:])+"\n"), 0o600); err != nil {
		return s, err
	}
	return s, nil
}

// hubJSON calls the hub and decodes a JSON answer, requiring the given status.
func hubJSON(ctx context.Context, client *http.Client, method, u string, body, out any, want int) error {
	status, err := hubCall(ctx, client, method, u, body, out)
	if err != nil {
		return err
	}
	if status != want {
		return fmt.Errorf("unexpected answer %d", status)
	}
	return nil
}

// hubCall does one JSON request. It returns status 0 with an error for network failures, and
// the status with an error carrying the hub's message for 4xx/5xx answers.
func hubCall(ctx context.Context, client *http.Client, method, u string, body, out any) (int, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if resp.StatusCode >= 400 {
		var e struct {
			Error string `json:"error"`
		}
		msg := strings.TrimSpace(string(raw))
		if json.Unmarshal(raw, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		return resp.StatusCode, fmt.Errorf("%s (%d)", msg, resp.StatusCode)
	}
	if out != nil && len(raw) > 0 && resp.StatusCode != http.StatusAccepted {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp.StatusCode, fmt.Errorf("decode answer: %w", err)
		}
	}
	return resp.StatusCode, nil
}
