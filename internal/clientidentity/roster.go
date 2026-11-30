package clientidentity

import (
	"context"
	"crypto/ed25519"
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/ourchive/ourchive/internal/identity"
)

// currentRoster returns the newest device list for hubID: the hub's copy or this device's own,
// whichever has the higher version, so a new list never drops devices another device added (a
// restore from the phrase used to replace the whole list with just itself). The hub's copy is
// checked against the account key and hub ID and kept locally when it's newer. If the hub can't
// answer (an older hub, or offline), this device's copy is used. nil means neither has one.
func (m *Manager) currentRoster(ctx context.Context, hubID string) (*identity.Roster, error) {
	acct, err := m.accountKey(hubID)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	if m.id == nil {
		m.mu.Unlock()
		return nil, ErrLocked
	}
	var local *identity.Roster
	if signed, ok := m.id.Rosters[hubID]; ok {
		local, _ = identity.VerifyRoster(signed, hubID)
	}
	m.mu.Unlock()

	signed, err := m.fetchRoster(ctx, hubID, acct)
	if err != nil {
		var he *HubError
		if !errors.As(err, &he) || (he.Status != http.StatusNotFound && he.Status != http.StatusMethodNotAllowed) {
			log.Printf("device list from hub %s: %v (using this device's copy)", hubID, err)
		}
		return local, nil
	}
	if signed == nil {
		return local, nil
	}
	remote, err := identity.VerifyRoster(*signed, hubID)
	if err != nil || !remote.AccountPubkey.Equal(acct.Public().(ed25519.PublicKey)) {
		log.Printf("hub %s sent a device list that doesn't check out; using this device's copy", hubID)
		return local, nil
	}
	if local != nil && local.Version >= remote.Version {
		return local, nil
	}
	if err := m.update(func(id *identity.Identity) error {
		id.Rosters[hubID] = *signed
		return nil
	}); err != nil {
		return nil, err
	}
	return remote, nil
}

// fetchRoster asks the hub for the account's latest signed device list.
func (m *Manager) fetchRoster(ctx context.Context, hubID string, acct ed25519.PrivateKey) (*identity.Signed, error) {
	mem, ok := m.membership(hubID)
	if !ok {
		return nil, ErrNotMember
	}
	return m.fetchRosterAt(ctx, mem.URL, hubID, acct)
}

func (m *Manager) fetchRosterAt(ctx context.Context, hubURL, hubID string, acct ed25519.PrivateKey) (*identity.Signed, error) {
	ts := m.now().Unix()
	body := map[string]any{
		"account_pubkey": acct.Public().(ed25519.PublicKey),
		"ts":             ts,
		"sig":            identity.SignAction(acct, identity.ActionRosterGet, hubID, strconv.FormatInt(ts, 10)),
	}
	var out struct {
		Roster *identity.Signed `json:"roster"`
	}
	if err := m.call(ctx, http.MethodPost, hubURL+"/api/identity/roster/latest", "", body, &out, nil); err != nil {
		return nil, err
	}
	return out.Roster, nil
}

// Recognize finds this identity's account on a hub it isn't recorded on yet, as after a restore
// from the recovery phrase, which brings back the keys but not the hub list. The account key for
// a hub derives from the hub's ID, so the app asks the hub whether that key is one of its
// members' (by reading the key's device list). If it is, the hub goes back on the identity's
// list with the hub's device list, and signing in then adds this device to that list instead of
// replacing it. It reports false when the hub doesn't know the key (or is too old to say).
func (m *Manager) Recognize(ctx context.Context, hubURL string) (bool, error) {
	pin, err := m.CheckHub(ctx, hubURL)
	if err != nil {
		return false, err
	}
	if _, ok := m.membership(pin.HubID); ok {
		return true, nil
	}
	acct, err := m.accountKey(pin.HubID)
	if err != nil {
		return false, err
	}
	signed, err := m.fetchRosterAt(ctx, hubURL, pin.HubID, acct)
	var he *HubError
	if errors.As(err, &he) && (he.Status == http.StatusUnauthorized || he.Status == http.StatusNotFound || he.Status == http.StatusMethodNotAllowed) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var roster *identity.Signed
	if signed != nil {
		if r, err := identity.VerifyRoster(*signed, pin.HubID); err == nil && r.AccountPubkey.Equal(acct.Public().(ed25519.PublicKey)) {
			roster = signed
		}
	}
	err = m.update(func(id *identity.Identity) error {
		for _, h := range id.Hubs {
			if h.HubID == pin.HubID {
				return nil
			}
		}
		id.Hubs = append(id.Hubs, identity.HubMembership{
			HubID: pin.HubID, HubPubkey: pin.HubPubkey, URL: hubURL, Name: pin.Name,
			JoinedAt: m.now().UTC().Truncate(time.Second),
		})
		if roster != nil {
			id.Rosters[pin.HubID] = *roster
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	log.Printf("identity: found your account on %s again", hubURL)
	return true, nil
}
