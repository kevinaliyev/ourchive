package clientidentity

import (
	"context"
	"crypto/ed25519"
	"net/http"
	"net/url"
	"time"

	"github.com/ourchive/ourchive/internal/identity"
)

// PendingServer is a headless server waiting to be paired, as the hub describes it. The app shows
// the name and fingerprint so the user can check them against what the server printed.
type PendingServer struct {
	Name         string            `json:"name"`
	DevicePubkey ed25519.PublicKey `json:"device_pubkey"`
	Fingerprint  string            `json:"fingerprint"`
	ExpiresAt    time.Time         `json:"expires_at"`
}

// LookupServer asks the hub which server a pairing code belongs to. sessionToken is this app's
// session on that hub ("Devices → Add a server", design §9).
func (m *Manager) LookupServer(ctx context.Context, hubID, code, sessionToken string) (*PendingServer, error) {
	mem, ok := m.membership(hubID)
	if !ok {
		return nil, ErrNotMember
	}
	var p PendingServer
	if err := m.call(ctx, http.MethodGet, mem.URL+"/api/identity/pairing/"+url.PathEscape(code), sessionToken, nil, &p, nil); err != nil {
		return nil, err
	}
	return &p, nil
}

// PairServer approves a pairing code: it issues a host-only (server) certificate for the server's
// key on this hub and sends a device list that adds the server. The server then collects the
// certificate itself. It returns the server that was paired.
func (m *Manager) PairServer(ctx context.Context, hubID, code, sessionToken string) (*PendingServer, error) {
	mem, ok := m.membership(hubID)
	if !ok {
		return nil, ErrNotMember
	}
	p, err := m.LookupServer(ctx, hubID, code, sessionToken)
	if err != nil {
		return nil, err
	}
	acct, _, err := m.keys(hubID)
	if err != nil {
		return nil, err
	}
	cert, err := identity.IssueCert(acct, hubID, p.DevicePubkey, identity.KindServer, p.Name, m.now())
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	var prev *identity.Roster
	if signed, ok := m.id.Rosters[hubID]; ok {
		prev, _ = identity.VerifyRoster(signed, hubID)
	}
	m.mu.Unlock()
	roster, err := m.rosterWith(hubID, acct, prev, identity.RosterDevice{Pubkey: p.DevicePubkey, Kind: identity.KindServer, Name: p.Name})
	if err != nil {
		return nil, err
	}
	body := map[string]any{"cert": cert, "roster": roster}
	if err := m.call(ctx, http.MethodPost, mem.URL+"/api/identity/pairing/"+url.PathEscape(code)+"/complete", sessionToken, body, nil, nil); err != nil {
		return nil, err
	}
	if err := m.update(func(id *identity.Identity) error {
		id.Rosters[hubID] = roster
		return nil
	}); err != nil {
		return nil, err
	}
	return p, nil
}

// rosterWith signs the next device list for hubID: prev's devices with d added (or replaced).
func (m *Manager) rosterWith(hubID string, acct ed25519.PrivateKey, prev *identity.Roster, d identity.RosterDevice) (identity.Signed, error) {
	version := uint64(m.now().Unix())
	devices := []identity.RosterDevice{}
	if prev != nil {
		if prev.Version >= version {
			version = prev.Version + 1
		}
		for _, old := range prev.Devices {
			if !old.Pubkey.Equal(d.Pubkey) {
				devices = append(devices, old)
			}
		}
	}
	devices = append(devices, d)
	return identity.SignRoster(acct, identity.Roster{HubID: hubID, Version: version, Devices: devices, IssuedAt: m.now()})
}
