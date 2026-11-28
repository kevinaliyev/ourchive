package clientidentity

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
	"strconv"
	"strings"
	"time"

	"github.com/ourchive/ourchive/internal/identity"
)

// SessionCookieName must match auth.SessionCookieName on the hub.
const SessionCookieName = "ourchive_session"

// HubError is a refusal from a hub, with its HTTP status and message.
type HubError struct {
	Status int
	Msg    string
}

func (e *HubError) Error() string { return e.Msg }

// HubPin is what /api/health says about a hub's identity.
type HubPin struct {
	HubID      string            `json:"hub_id"`
	HubPubkey  ed25519.PublicKey `json:"-"`
	Name       string            `json:"name"`
	APIVersion int               `json:"api_version"`
}

// Session is a hub session the app opened with its identity.
type Session struct {
	HubID   string
	Token   string
	Expires time.Time
}

// CheckHub reads a hub's identity and checks it against what this identity
// pinned when it joined (trust on first use, §8.1). A hub that kept its
// address but changed its key is refused.
func (m *Manager) CheckHub(ctx context.Context, hubURL string) (*HubPin, error) {
	var h struct {
		Status     string `json:"status"`
		HubName    string `json:"hub_name"`
		HubID      string `json:"hub_id"`
		HubPubkey  string `json:"hub_pubkey"`
		APIVersion int    `json:"api_version"`
	}
	if err := m.call(ctx, http.MethodGet, hubURL+"/api/health", "", nil, &h, nil); err != nil {
		return nil, err
	}
	if h.Status != "ok" {
		return nil, errors.New("this address doesn't look like an Ourchive hub")
	}
	if h.HubID == "" {
		return nil, errors.New("this hub is too old for Ourchive identities; ask its admin to update it")
	}
	pub, err := base64.StdEncoding.DecodeString(h.HubPubkey)
	if err != nil || !identity.CheckHubID(h.HubID, pub) {
		return nil, errors.New("this hub's identity doesn't check out (its ID doesn't match its key)")
	}
	pin := &HubPin{HubID: h.HubID, HubPubkey: pub, Name: h.HubName, APIVersion: h.APIVersion}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.id != nil {
		for _, mem := range m.id.Hubs {
			if mem.URL == hubURL && mem.HubID != pin.HubID {
				return nil, ErrHubKeyChanged
			}
			if mem.HubID == pin.HubID && !bytes.Equal(mem.HubPubkey, pub) {
				return nil, ErrHubKeyChanged
			}
		}
	}
	return pin, nil
}

// JoinOptions describe joining a hub with an invite (§8.4).
type JoinOptions struct {
	HubURL string
	Invite string
	// Separate uses Override instead of the default profile for this hub (D8).
	Separate bool
	Override identity.Profile
}

// JoinPreview is what the join prompt shows before anything is sent.
type JoinPreview struct {
	HubURL  string           `json:"hub_url"`
	HubName string           `json:"hub_name"`
	HubID   string           `json:"hub_id"`
	Profile identity.Profile `json:"profile"`
	Member  bool             `json:"member"`
}

// PreviewJoin checks the hub and returns what joining would send.
func (m *Manager) PreviewJoin(ctx context.Context, hubURL string) (*JoinPreview, error) {
	if !m.Unlocked() {
		return nil, ErrLocked
	}
	pin, err := m.CheckHub(ctx, hubURL)
	if err != nil {
		return nil, err
	}
	_, member := m.membership(pin.HubID)
	m.mu.Lock()
	p := m.id.Profile
	m.mu.Unlock()
	p.Avatar = nil
	return &JoinPreview{HubURL: hubURL, HubName: pin.Name, HubID: pin.HubID, Profile: p, Member: member}, nil
}

// Join creates an account on the hub from an invite and signs in.
func (m *Manager) Join(ctx context.Context, opts JoinOptions) (*Session, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	pin, err := m.CheckHub(ctx, opts.HubURL)
	if err != nil {
		return nil, err
	}
	if _, ok := m.membership(pin.HubID); ok {
		return nil, ErrAlreadyMember
	}
	invite := strings.TrimSpace(opts.Invite)
	if invite == "" {
		return nil, errors.New("an invite code is required")
	}
	m.mu.Lock()
	if m.id == nil {
		m.mu.Unlock()
		return nil, ErrLocked
	}
	profile := m.id.Profile
	m.mu.Unlock()
	var override *identity.Profile
	if opts.Separate {
		p, err := CheckProfile(opts.Override)
		if err != nil {
			return nil, err
		}
		profile, override = p, &p
	}

	acct, dev, err := m.keys(pin.HubID)
	if err != nil {
		return nil, err
	}
	cert, roster, err := m.bundle(pin.HubID, acct, dev, nil)
	if err != nil {
		return nil, err
	}
	body := map[string]any{
		"cert":         cert,
		"roster":       roster,
		"invite":       invite,
		"email":        profile.Email,
		"display_name": profile.DisplayName,
		"sig":          identity.SignAction(acct, identity.ActionJoin, pin.HubID, invite, profile.Email, profile.DisplayName),
	}
	if len(profile.Avatar) > 0 {
		body["avatar"] = profile.Avatar
	}
	var sess *Session
	if err := m.call(ctx, http.MethodPost, opts.HubURL+"/api/identity/join", "", body, nil, func(resp *http.Response) {
		sess = sessionFrom(resp, pin.HubID)
	}); err != nil {
		return nil, err
	}
	if err := m.recordMembership(pin, opts.HubURL, override, roster); err != nil {
		return nil, fmt.Errorf("joined, but couldn't save the hub to your identity: %w", err)
	}
	return requireSession(sess)
}

// Link attaches this identity to the account the app is already signed in to
// on the hub (through the browser handoff, §8.5), and returns a new session
// opened with the device key.
func (m *Manager) Link(ctx context.Context, hubURL, sessionToken string) (*Session, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	pin, err := m.CheckHub(ctx, hubURL)
	if err != nil {
		return nil, err
	}
	if _, ok := m.membership(pin.HubID); ok {
		return nil, ErrAlreadyMember
	}
	var status struct {
		User *struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	if err := m.call(ctx, http.MethodGet, hubURL+"/api/auth/status", sessionToken, nil, &status, nil); err != nil {
		return nil, err
	}
	if status.User == nil || status.User.ID == "" {
		return nil, errors.New("sign in to this hub first, then link it")
	}
	acct, dev, err := m.keys(pin.HubID)
	if err != nil {
		return nil, err
	}
	cert, roster, err := m.bundle(pin.HubID, acct, dev, nil)
	if err != nil {
		return nil, err
	}
	body := map[string]any{
		"cert":   cert,
		"roster": roster,
		"sig":    identity.SignAction(acct, identity.ActionLink, pin.HubID, status.User.ID),
	}
	var sess *Session
	if err := m.call(ctx, http.MethodPost, hubURL+"/api/identity/link", sessionToken, body, nil, func(resp *http.Response) {
		sess = sessionFrom(resp, pin.HubID)
	}); err != nil {
		return nil, err
	}
	if err := m.recordMembership(pin, hubURL, nil, roster); err != nil {
		return nil, fmt.Errorf("linked, but couldn't save the hub to your identity: %w", err)
	}
	return requireSession(sess)
}

// SignIn opens a session on a hub the identity is on, with this device's key
// (§8.2). If the hub doesn't list this device yet, the device list is pushed
// once and the sign-in retried.
func (m *Manager) SignIn(ctx context.Context, hubURL string) (*Session, error) {
	pin, err := m.CheckHub(ctx, hubURL)
	if err != nil {
		return nil, err
	}
	if _, ok := m.membership(pin.HubID); !ok {
		return nil, ErrNotMember
	}
	sess, err := m.signInOnce(ctx, hubURL, pin.HubID)
	var he *HubError
	if errors.As(err, &he) && he.Status == http.StatusForbidden && m.needsRosterPush(pin.HubID) {
		if perr := m.PushRoster(ctx, pin.HubID); perr != nil {
			return nil, perr
		}
		return m.signInOnce(ctx, hubURL, pin.HubID)
	}
	if err == nil {
		m.updateURL(pin, hubURL)
	}
	return sess, err
}

func (m *Manager) signInOnce(ctx context.Context, hubURL, hubID string) (*Session, error) {
	acct, dev, err := m.keys(hubID)
	if err != nil {
		return nil, err
	}
	var ch struct {
		Nonce string `json:"nonce"`
		HubID string `json:"hub_id"`
	}
	if err := m.call(ctx, http.MethodPost, hubURL+"/api/identity/challenge", "", nil, &ch, nil); err != nil {
		return nil, err
	}
	if ch.HubID != hubID {
		return nil, ErrHubKeyChanged
	}
	cert, err := identity.IssueCert(acct, hubID, dev.Public().(ed25519.PublicKey), identity.KindDevice, m.opts.DeviceName, m.now())
	if err != nil {
		return nil, err
	}
	ts := m.now().Unix()
	body := map[string]any{
		"cert":  cert,
		"nonce": ch.Nonce,
		"ts":    ts,
		"sig":   identity.SignAction(dev, identity.ActionSignIn, hubID, ch.Nonce, strconv.FormatInt(ts, 10)),
	}
	var sess *Session
	if err := m.call(ctx, http.MethodPost, hubURL+"/api/identity/session", "", body, nil, func(resp *http.Response) {
		sess = sessionFrom(resp, hubID)
	}); err != nil {
		return nil, err
	}
	return requireSession(sess)
}

// needsRosterPush reports whether the stored device list for a hub lacks this device.
func (m *Manager) needsRosterPush(hubID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.id == nil || m.dev == nil {
		return false
	}
	signed, ok := m.id.Rosters[hubID]
	if !ok {
		return true
	}
	r, err := identity.VerifyRoster(signed, hubID)
	if err != nil {
		return true
	}
	dev, err := m.dev.DeviceKey(hubID)
	if err != nil {
		return false
	}
	return !r.Contains(dev.Public().(ed25519.PublicKey))
}

// PushRoster sends a newer device list to one hub: the devices it already
// listed plus this one.
func (m *Manager) PushRoster(ctx context.Context, hubID string) error {
	mem, ok := m.membership(hubID)
	if !ok {
		return ErrNotMember
	}
	acct, dev, err := m.keys(hubID)
	if err != nil {
		return err
	}
	m.mu.Lock()
	var prev *identity.Roster
	if signed, ok := m.id.Rosters[hubID]; ok {
		prev, _ = identity.VerifyRoster(signed, hubID)
	}
	m.mu.Unlock()
	_, roster, err := m.bundle(hubID, acct, dev, prev)
	if err != nil {
		return err
	}
	if err := m.call(ctx, http.MethodPut, mem.URL+"/api/identity/roster", "", map[string]any{"roster": roster}, nil, nil); err != nil {
		return err
	}
	return m.update(func(id *identity.Identity) error {
		id.Rosters[hubID] = roster
		return nil
	})
}

// PushRosters sends this device's updated device list to every hub the
// identity is on, as after a restore on a new device. It returns the hubs
// that failed, by hub ID.
func (m *Manager) PushRosters(ctx context.Context) map[string]error {
	m.mu.Lock()
	var ids []string
	if m.id != nil {
		for _, h := range m.id.Hubs {
			ids = append(ids, h.HubID)
		}
	}
	m.mu.Unlock()
	failed := map[string]error{}
	for _, id := range ids {
		if !m.needsRosterPush(id) {
			continue
		}
		if err := m.PushRoster(ctx, id); err != nil {
			failed[id] = err
		}
	}
	return failed
}

// bundle makes this device's certificate and the next device list: the
// devices in prev (if any) plus this one.
func (m *Manager) bundle(hubID string, acct, dev ed25519.PrivateKey, prev *identity.Roster) (identity.Signed, identity.Signed, error) {
	devPub := dev.Public().(ed25519.PublicKey)
	cert, err := identity.IssueCert(acct, hubID, devPub, identity.KindDevice, m.opts.DeviceName, m.now())
	if err != nil {
		return identity.Signed{}, identity.Signed{}, err
	}
	version := uint64(m.now().Unix())
	devices := []identity.RosterDevice{}
	if prev != nil {
		if prev.Version >= version {
			version = prev.Version + 1
		}
		for _, d := range prev.Devices {
			if !d.Pubkey.Equal(devPub) {
				devices = append(devices, d)
			}
		}
	}
	devices = append(devices, identity.RosterDevice{Pubkey: devPub, Kind: identity.KindDevice, Name: m.opts.DeviceName})
	roster, err := identity.SignRoster(acct, identity.Roster{HubID: hubID, Version: version, Devices: devices, IssuedAt: m.now()})
	return cert, roster, err
}

func (m *Manager) recordMembership(pin *HubPin, hubURL string, override *identity.Profile, roster identity.Signed) error {
	return m.update(func(id *identity.Identity) error {
		id.Hubs = append(id.Hubs, identity.HubMembership{
			HubID:           pin.HubID,
			HubPubkey:       pin.HubPubkey,
			URL:             hubURL,
			Name:            pin.Name,
			JoinedAt:        m.now().UTC().Truncate(time.Second),
			ProfileOverride: override,
		})
		id.Rosters[pin.HubID] = roster
		return nil
	})
}

// updateURL follows a hub that moved to a new address: keys derive from the
// hub ID, not the URL.
func (m *Manager) updateURL(pin *HubPin, hubURL string) {
	mem, ok := m.membership(pin.HubID)
	if !ok || (mem.URL == hubURL && mem.Name == pin.Name) {
		return
	}
	_ = m.update(func(id *identity.Identity) error {
		for i := range id.Hubs {
			if id.Hubs[i].HubID == pin.HubID {
				id.Hubs[i].URL = hubURL
				if pin.Name != "" {
					id.Hubs[i].Name = pin.Name
				}
			}
		}
		return nil
	})
}

// call sends a JSON request to a hub and decodes the reply. A non-2xx reply
// becomes a *HubError carrying the hub's message.
func (m *Manager) call(ctx context.Context, method, target, sessionToken string, body, out any, onResp func(*http.Response)) error {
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
	if sessionToken != "" {
		req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: sessionToken})
	}
	resp, err := m.http.Do(req)
	if err != nil {
		u, _ := url.Parse(target)
		host := target
		if u != nil {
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

func sessionFrom(resp *http.Response, hubID string) *Session {
	for _, c := range resp.Cookies() {
		if c.Name != SessionCookieName || c.Value == "" {
			continue
		}
		exp := c.Expires
		if exp.IsZero() && c.MaxAge > 0 {
			exp = time.Now().Add(time.Duration(c.MaxAge) * time.Second)
		}
		return &Session{HubID: hubID, Token: c.Value, Expires: exp}
	}
	return nil
}

func requireSession(s *Session) (*Session, error) {
	if s == nil {
		return nil, errors.New("the hub didn't open a session")
	}
	return s, nil
}

// ParseInvite reads what a user pastes into the join prompt:
//
//	https://hub.example/join#CODE
//	ourchive://join?hub=https://hub.example&invite=CODE
//	CODE (with the hub address given separately)
//
// It returns the hub address (not yet normalized) and the invite code.
func ParseInvite(input, hubAddress string) (hub, invite string, err error) {
	input = strings.TrimSpace(input)
	hubAddress = strings.TrimSpace(hubAddress)
	if input == "" {
		return "", "", errors.New("paste an invite link or code")
	}
	lower := strings.ToLower(input)
	switch {
	case strings.HasPrefix(lower, "ourchive:"):
		u, perr := url.Parse(input)
		if perr != nil {
			return "", "", errors.New("this ourchive:// link can't be read")
		}
		q := u.Query()
		hub, invite = q.Get("hub"), q.Get("invite")
	case strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://"):
		u, perr := url.Parse(input)
		if perr != nil || u.Host == "" {
			return "", "", errors.New("this invite link can't be read")
		}
		hub = u.Scheme + "://" + u.Host
		invite = strings.TrimPrefix(u.Fragment, "invite=")
		if invite == "" {
			invite = u.Query().Get("invite")
		}
	default:
		hub, invite = hubAddress, input
	}
	invite = strings.TrimSpace(invite)
	if hub == "" {
		return "", "", errors.New("enter the hub's address too")
	}
	if invite == "" {
		return "", "", errors.New("this link has no invite code in it")
	}
	return hub, invite, nil
}
