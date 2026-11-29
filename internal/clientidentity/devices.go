package clientidentity

import (
	"context"
	"crypto/ed25519"
	"errors"
	"net/http"

	"github.com/ourchive/ourchive/internal/identity"
)

// DeviceView is one entry in this identity's device list on a hub ("Devices" in the app).
type DeviceView struct {
	Pubkey      ed25519.PublicKey `json:"pubkey"`
	Kind        string            `json:"kind"` // "device" (an app install) or "server"
	Name        string            `json:"name"`
	Fingerprint string            `json:"fingerprint"`
	// This marks the app install doing the listing; it can't remove itself.
	This bool `json:"this"`
}

// ErrRemoveThisDevice refuses removing the device that is doing the removing.
var ErrRemoveThisDevice = errors.New("this is the device you're using; remove it from another device")

// Devices lists the device list this identity last sent to hubID.
func (m *Manager) Devices(hubID string) ([]DeviceView, error) {
	_, dev, err := m.keys(hubID)
	if err != nil {
		return nil, err
	}
	self := dev.Public().(ed25519.PublicKey)
	m.mu.Lock()
	if m.id == nil { // locked since keys() above
		m.mu.Unlock()
		return nil, ErrLocked
	}
	signed, ok := m.id.Rosters[hubID]
	m.mu.Unlock()
	out := []DeviceView{}
	if !ok {
		return out, nil
	}
	r, err := identity.VerifyRoster(signed, hubID)
	if err != nil {
		return nil, err
	}
	for _, d := range r.Devices {
		out = append(out, DeviceView{
			Pubkey: d.Pubkey, Kind: string(d.Kind), Name: d.Name,
			Fingerprint: identity.Fingerprint(d.Pubkey), This: d.Pubkey.Equal(self),
		})
	}
	return out, nil
}

// CertifyHost vouches for this computer's own contributing connection on hubID: it issues a
// host-only (server) certificate for the connection's existing key and makes sure the device list
// names it, so the hub can link the machine to it. Host-only keys can't open sessions, so the
// key stays where it is today, in the agent's config. The list is only re-sent when the key isn't
// on it yet.
func (m *Manager) CertifyHost(ctx context.Context, hubID string, pub ed25519.PublicKey, name string) (identity.Signed, error) {
	mem, ok := m.membership(hubID)
	if !ok {
		return identity.Signed{}, ErrNotMember
	}
	acct, dev, err := m.keys(hubID)
	if err != nil {
		return identity.Signed{}, err
	}
	if dev.Public().(ed25519.PublicKey).Equal(pub) {
		return identity.Signed{}, errors.New("refusing to certify this app's own device key as a host")
	}
	cert, err := identity.IssueCert(acct, hubID, pub, identity.KindServer, name, m.now())
	if err != nil {
		return identity.Signed{}, err
	}
	m.mu.Lock()
	if m.id == nil {
		m.mu.Unlock()
		return identity.Signed{}, ErrLocked
	}
	var prev *identity.Roster
	if signed, ok := m.id.Rosters[hubID]; ok {
		prev, _ = identity.VerifyRoster(signed, hubID)
	}
	m.mu.Unlock()
	if prev != nil {
		for _, d := range prev.Devices {
			if d.Pubkey.Equal(pub) && d.Kind == identity.KindServer {
				return cert, nil
			}
		}
	}
	roster, err := m.rosterWith(hubID, acct, prev, identity.RosterDevice{Pubkey: pub, Kind: identity.KindServer, Name: name})
	if err != nil {
		return identity.Signed{}, err
	}
	if err := m.call(ctx, http.MethodPut, mem.URL+"/api/identity/roster", "", map[string]any{"roster": roster}, nil, nil); err != nil {
		return identity.Signed{}, err
	}
	if err := m.update(func(id *identity.Identity) error {
		id.Rosters[hubID] = roster
		return nil
	}); err != nil {
		return identity.Signed{}, err
	}
	return cert, nil
}

// RemoveDevice signs a device list without pubkey and sends it to the hub. The hub then ends that
// device's sessions, and a paired server is refused by the tunnel. This identity's other hubs
// keep their own lists; a device is removed one hub at a time.
func (m *Manager) RemoveDevice(ctx context.Context, hubID string, pubkey ed25519.PublicKey) error {
	mem, ok := m.membership(hubID)
	if !ok {
		return ErrNotMember
	}
	acct, dev, err := m.keys(hubID)
	if err != nil {
		return err
	}
	if dev.Public().(ed25519.PublicKey).Equal(pubkey) {
		return ErrRemoveThisDevice
	}
	m.mu.Lock()
	if m.id == nil { // locked since keys() above
		m.mu.Unlock()
		return ErrLocked
	}
	signed, ok := m.id.Rosters[hubID]
	m.mu.Unlock()
	if !ok {
		return errors.New("this hub has no device list from this identity yet")
	}
	prev, err := identity.VerifyRoster(signed, hubID)
	if err != nil {
		return err
	}
	version := uint64(m.now().Unix())
	if prev.Version >= version {
		version = prev.Version + 1
	}
	kept := []identity.RosterDevice{}
	found := false
	for _, d := range prev.Devices {
		if d.Pubkey.Equal(pubkey) {
			found = true
			continue
		}
		kept = append(kept, d)
	}
	if !found {
		return errors.New("that device isn't in the device list")
	}
	roster, err := identity.SignRoster(acct, identity.Roster{HubID: hubID, Version: version, Devices: kept, IssuedAt: m.now()})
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
