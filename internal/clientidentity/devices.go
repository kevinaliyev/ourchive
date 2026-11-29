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
