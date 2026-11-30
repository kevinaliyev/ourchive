// Package devicekeys holds this app install's device keys and signs in to hubs with them
// (design §8.2, §10): the device secret, the certificate the identity issued for this device on
// each hub, and a keeper that keeps those hubs signed in.
//
// None of it needs the master secret, so the app's background service holds it and keeps hubs
// signed in while the window is closed or the identity is locked. The window keeps the identity
// and hands the service a certificate for each hub (Certify). Without the app's service, the
// window runs the same keeper itself.
package devicekeys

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
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/ourchive/ourchive/internal/hubaddr"
	"github.com/ourchive/ourchive/internal/identity"
	"github.com/ourchive/ourchive/internal/securestore"
)

// SessionCookieName must match auth.SessionCookieName on the hub.
const SessionCookieName = "ourchive_session"

var (
	// ErrNoCert means this device has no certificate for the hub yet: the identity has to be
	// unlocked once so the window can issue one.
	ErrNoCert = errors.New("this device can't sign in to this hub by itself yet; unlock your identity to sign in")
	// ErrHubChanged refuses a hub whose ID or key differs from the one pinned when the identity
	// joined it (§8.1).
	ErrHubChanged = errors.New("this hub's identity key has changed since you joined it; it may not be the same hub. Ask its admin before going on")
	// ErrNoDevice means this install has no device secret yet.
	ErrNoDevice = errors.New("this device has no device secret yet")
)

// HubError is a refusal from a hub, with its HTTP status and message.
type HubError struct {
	Status int
	Msg    string
}

func (e *HubError) Error() string { return e.Msg }

// Cert is what key sign-in needs for one hub: the hub's address and the identity pinned for it,
// and this device's certificate there, signed by the account key.
type Cert struct {
	HubID     string            `json:"hub_id"`
	HubPubkey ed25519.PublicKey `json:"hub_pubkey"`
	URL       string            `json:"url"`
	Cert      identity.Signed   `json:"cert"`
}

// Session is a hub session opened with the device key.
type Session struct {
	Token   string
	Expires time.Time
}

// Options configures Open.
type Options struct {
	// Dir holds device.secret and device.certs (the identity folder).
	Dir string
	// HTTP reaches hubs.
	HTTP *http.Client
	// Now is the clock (tests).
	Now func() time.Time
}

// Keyring is this install's device secret and its certificates, kept in Dir.
type Keyring struct {
	dir  string
	http *http.Client
	now  func() time.Time

	mu    sync.Mutex
	dev   *identity.DeviceSecret
	certs map[string]Cert // by hub ID
}

type certFile struct {
	Certs []Cert `json:"certs"`
}

// Open reads the keyring in opts.Dir. A missing device secret isn't an error; Ensure makes one.
func Open(opts Options) (*Keyring, error) {
	if opts.Dir == "" {
		return nil, errors.New("devicekeys: Dir is required")
	}
	if opts.HTTP == nil {
		opts.HTTP = &http.Client{Timeout: 30 * time.Second}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	r := &Keyring{dir: opts.Dir, http: opts.HTTP, now: opts.Now, certs: map[string]Cert{}}
	data, err := os.ReadFile(r.certsPath())
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		var f certFile
		if err := json.Unmarshal(data, &f); err != nil {
			return nil, fmt.Errorf("damaged %s: %w", r.certsPath(), err)
		}
		for _, c := range f.Certs {
			r.certs[c.HubID] = c
		}
	}
	return r, nil
}

func (r *Keyring) secretPath() string { return filepath.Join(r.dir, "device.secret") }
func (r *Keyring) certsPath() string  { return filepath.Join(r.dir, "device.certs") }

// Ensure makes this install's device secret if there is none yet. An existing secret that
// can't be read is an error, never replaced.
func (r *Keyring) Ensure() error {
	err := r.load()
	if err == nil || !errors.Is(err, ErrNoDevice) {
		return err
	}
	d, err := identity.NewDeviceSecret()
	if err != nil {
		return err
	}
	if err := securestore.WriteFile(r.secretPath(), d[:], true); err != nil {
		return err
	}
	r.mu.Lock()
	r.dev = &d
	r.mu.Unlock()
	return nil
}

func (r *Keyring) load() error {
	r.mu.Lock()
	loaded := r.dev != nil
	r.mu.Unlock()
	if loaded {
		return nil
	}
	raw, err := securestore.ReadFile(r.secretPath())
	if errors.Is(err, os.ErrNotExist) {
		return ErrNoDevice
	}
	if err != nil {
		return fmt.Errorf("read device secret: %w", err)
	}
	defer clear(raw)
	if len(raw) != identity.SecretSize {
		return errors.New("device secret is malformed")
	}
	var d identity.DeviceSecret
	copy(d[:], raw)
	r.mu.Lock()
	if r.dev == nil {
		r.dev = &d
	}
	r.mu.Unlock()
	return nil
}

func (r *Keyring) deviceKey(hubID string) (ed25519.PrivateKey, error) {
	if err := r.load(); err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dev.DeviceKey(hubID)
}

// PublicKey returns this device's key for a hub.
func (r *Keyring) PublicKey(hubID string) (ed25519.PublicKey, error) {
	k, err := r.deviceKey(hubID)
	if err != nil {
		return nil, err
	}
	return k.Public().(ed25519.PublicKey), nil
}

// Certify stores a certificate after checking that it is a device certificate for this device's
// own key on that hub, and that the hub ID matches the pinned hub key. A hub at the same address
// under another ID replaces the old entry.
func (r *Keyring) Certify(c Cert) error {
	norm, err := hubaddr.Normalize(c.URL)
	if err != nil {
		return err
	}
	c.URL = norm
	if !identity.CheckHubID(c.HubID, c.HubPubkey) {
		return errors.New("the hub ID doesn't match the hub key")
	}
	cert, err := identity.VerifyCert(c.Cert, c.HubID)
	if err != nil {
		return fmt.Errorf("certificate: %w", err)
	}
	if cert.Kind != identity.KindDevice {
		return errors.New("certificate isn't for an app device")
	}
	pub, err := r.PublicKey(c.HubID)
	if err != nil {
		return err
	}
	if !cert.DevicePubkey.Equal(pub) {
		return errors.New("certificate is for another device's key")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, old := range r.certs {
		if id != c.HubID && old.URL == c.URL {
			delete(r.certs, id)
		}
	}
	r.certs[c.HubID] = c
	return r.saveLocked()
}

// Forget drops the certificate for the hub at hubURL.
func (r *Keyring) Forget(hubURL string) error {
	norm, err := hubaddr.Normalize(hubURL)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	changed := false
	for id, c := range r.certs {
		if c.URL == norm {
			delete(r.certs, id)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return r.saveLocked()
}

// Certs lists the stored certificates, by address.
func (r *Keyring) Certs() []Cert {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Cert, 0, len(r.certs))
	for _, c := range r.certs {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].URL < out[j].URL })
	return out
}

// CertFor returns the certificate for the hub at hubURL.
func (r *Keyring) CertFor(hubURL string) (Cert, bool) {
	norm, err := hubaddr.Normalize(hubURL)
	if err != nil {
		return Cert{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.certs {
		if c.URL == norm {
			return c, true
		}
	}
	return Cert{}, false
}

func (r *Keyring) saveLocked() error {
	f := certFile{Certs: make([]Cert, 0, len(r.certs))}
	for _, c := range r.certs {
		f.Certs = append(f.Certs, c)
	}
	sort.Slice(f.Certs, func(i, j int) bool { return f.Certs[i].URL < f.Certs[j].URL })
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return securestore.WriteFileAtomic(r.certsPath(), data)
}

// SignIn opens a session on the hub at hubURL with this device's key and stored certificate
// (§8.2). The hub's ID and key are checked against the pinned ones first.
func (r *Keyring) SignIn(ctx context.Context, hubURL string) (*Session, error) {
	c, ok := r.CertFor(hubURL)
	if !ok {
		return nil, ErrNoCert
	}
	if err := r.checkHub(ctx, c); err != nil {
		return nil, err
	}
	dev, err := r.deviceKey(c.HubID)
	if err != nil {
		return nil, err
	}
	var ch struct {
		Nonce string `json:"nonce"`
		HubID string `json:"hub_id"`
	}
	if err := r.call(ctx, http.MethodPost, c.URL+"/api/identity/challenge", nil, &ch, nil); err != nil {
		return nil, err
	}
	if ch.HubID != c.HubID {
		return nil, ErrHubChanged
	}
	ts := r.now().Unix()
	body := map[string]any{
		"cert":  c.Cert,
		"nonce": ch.Nonce,
		"ts":    ts,
		"sig":   identity.SignAction(dev, identity.ActionSignIn, c.HubID, ch.Nonce, strconv.FormatInt(ts, 10)),
	}
	var sess *Session
	if err := r.call(ctx, http.MethodPost, c.URL+"/api/identity/session", body, nil, func(resp *http.Response) {
		sess = sessionFrom(resp)
	}); err != nil {
		return nil, err
	}
	if sess == nil {
		return nil, errors.New("the hub didn't open a session")
	}
	return sess, nil
}

// checkHub compares the hub's ID and key with the pinned ones.
func (r *Keyring) checkHub(ctx context.Context, c Cert) error {
	var h struct {
		Status    string `json:"status"`
		HubID     string `json:"hub_id"`
		HubPubkey string `json:"hub_pubkey"`
	}
	if err := r.call(ctx, http.MethodGet, c.URL+"/api/health", nil, &h, nil); err != nil {
		return err
	}
	pub, err := base64.StdEncoding.DecodeString(h.HubPubkey)
	if h.Status != "ok" || err != nil || h.HubID != c.HubID || !bytes.Equal(pub, c.HubPubkey) {
		return ErrHubChanged
	}
	return nil
}

// call sends a JSON request to a hub and decodes the reply. A non-2xx reply becomes a *HubError.
func (r *Keyring) call(ctx context.Context, method, target string, body, out any, onResp func(*http.Response)) error {
	var rdr io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(data)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, target, rdr)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := r.http.Do(req)
	if err != nil {
		host := target
		if u, perr := url.Parse(target); perr == nil {
			host = u.Host
		}
		return fmt.Errorf("could not reach %s: %w", host, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		if e.Error == "" {
			e.Error = resp.Status
		}
		return &HubError{Status: resp.StatusCode, Msg: e.Error}
	}
	if onResp != nil {
		onResp(resp)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return errors.New("unexpected reply from the hub")
		}
	}
	return nil
}

func sessionFrom(resp *http.Response) *Session {
	for _, c := range resp.Cookies() {
		if c.Name != SessionCookieName || c.Value == "" {
			continue
		}
		exp := c.Expires
		if exp.IsZero() && c.MaxAge > 0 {
			exp = time.Now().Add(time.Duration(c.MaxAge) * time.Second)
		}
		return &Session{Token: c.Value, Expires: exp}
	}
	return nil
}
