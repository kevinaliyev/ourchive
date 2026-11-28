// Package clientidentity is the app side of Ourchive identities (identity
// design phase 3): the identity file on this device, unlocking it (and
// keeping it unlocked through the OS secure store), the device secret, and the
// client half of the hub protocols: join, link, key sign-in and device-list
// updates. It holds no UI; clientcore exposes it to the window.
package clientidentity

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ourchive/ourchive/internal/identity"
)

// State is whether this device has an identity and whether it is unlocked.
type State string

const (
	StateNone     State = "none"
	StateLocked   State = "locked"
	StateUnlocked State = "unlocked"
)

var (
	ErrExists        = errors.New("this device already has an identity")
	ErrNoIdentity    = errors.New("this device has no identity yet")
	ErrLocked        = errors.New("unlock your identity first")
	ErrAlreadyMember = errors.New("your identity is already on this hub")
	ErrNotMember     = errors.New("your identity isn't on this hub")
	ErrHubKeyChanged = errors.New("this hub's identity key has changed since you joined it; it may not be the same hub. Ask its admin before going on")
)

// Options configures New.
type Options struct {
	// Dir holds identity.ourchive, device.secret and unlock.key.
	Dir string
	// HTTP is used for direct calls to hubs.
	HTTP *http.Client
	// DeviceName labels this device in certificates and device lists.
	DeviceName string
	// KDF overrides the identity file's Argon2id parameters (tests only).
	KDF *identity.KDFParams
	// Now is the clock (tests).
	Now func() time.Time
}

// Manager owns this device's identity.
type Manager struct {
	opts Options
	http *http.Client
	now  func() time.Time

	// opMu serializes operations that change the identity, so two joins can't
	// both save. mu guards the fields and is never held across network calls.
	opMu sync.Mutex
	mu   sync.Mutex
	id   *identity.Identity
	fk   *identity.FileKey
	dev  *identity.DeviceSecret
}

// New opens the identity directory. It doesn't unlock anything; call
// AutoUnlock for keep-unlocked devices.
func New(opts Options) (*Manager, error) {
	if opts.Dir == "" {
		return nil, errors.New("clientidentity: Dir is required")
	}
	if opts.HTTP == nil {
		opts.HTTP = &http.Client{Timeout: 30 * time.Second}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if strings.TrimSpace(opts.DeviceName) == "" {
		opts.DeviceName, _ = os.Hostname()
		if opts.DeviceName == "" {
			opts.DeviceName = "This device"
		}
	}
	if len(opts.DeviceName) > identity.MaxNameLength {
		opts.DeviceName = opts.DeviceName[:identity.MaxNameLength]
	}
	return &Manager{opts: opts, http: opts.HTTP, now: opts.Now}, nil
}

func (m *Manager) filePath() string   { return filepath.Join(m.opts.Dir, "identity.ourchive") }
func (m *Manager) devicePath() string { return filepath.Join(m.opts.Dir, "device.secret") }
func (m *Manager) unlockPath() string { return filepath.Join(m.opts.Dir, "unlock.key") }

// Status is what the UI shows about the identity.
type Status struct {
	State State `json:"state"`
	// Mode is the identity file's unlock mode ("password" or "password+secret").
	Mode    identity.FileMode `json:"mode,omitempty"`
	Profile *identity.Profile `json:"profile,omitempty"`
	Hubs    []HubMembership   `json:"hubs"`
	// KeepUnlocked reports whether an unlock key is stored on this device.
	KeepUnlocked bool `json:"keep_unlocked"`
	// SecureStore reports whether this OS lets the app keep the identity unlocked.
	SecureStore bool   `json:"secure_store"`
	DeviceName  string `json:"device_name"`
}

// HubMembership is one hub the identity is on, as the UI sees it.
type HubMembership struct {
	HubID           string    `json:"hub_id"`
	URL             string    `json:"url"`
	Name            string    `json:"name"`
	JoinedAt        time.Time `json:"joined_at"`
	SeparateProfile bool      `json:"separate_profile"`
}

// Status reports the identity's state. It never blocks on the network.
func (m *Manager) Status() Status {
	st := Status{Hubs: []HubMembership{}, SecureStore: SecureStoreAvailable(), DeviceName: m.opts.DeviceName}
	if _, err := os.Stat(m.unlockPath()); err == nil {
		st.KeepUnlocked = true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.id != nil {
		st.State = StateUnlocked
		st.Mode = m.fk.Mode()
		p := m.id.Profile
		p.Avatar = nil // the UI fetches it separately if it needs it
		st.Profile = &p
		for _, h := range m.id.Hubs {
			st.Hubs = append(st.Hubs, HubMembership{HubID: h.HubID, URL: h.URL, Name: h.Name, JoinedAt: h.JoinedAt, SeparateProfile: h.ProfileOverride != nil})
		}
		return st
	}
	data, err := os.ReadFile(m.filePath())
	if err != nil {
		st.State = StateNone
		return st
	}
	st.State = StateLocked
	if info, err := identity.Inspect(data); err == nil {
		st.Mode = info.Mode
	}
	return st
}

// Unlocked reports whether the identity is open in memory.
func (m *Manager) Unlocked() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.id != nil
}

// --- Creating, restoring and unlocking ---

// CreateOptions describe a new identity.
type CreateOptions struct {
	Profile  identity.Profile
	Password string
	// UseSecretKey selects password-plus-secret mode and makes a secret key.
	UseSecretKey bool
	// Passphrase is the optional BIP39 passphrase added to the recovery phrase.
	Passphrase string
}

// Created is shown to the user once, right after creating or restoring.
type Created struct {
	// Phrase is the 24-word recovery phrase (empty after a restore from a phrase).
	Phrase string `json:"phrase,omitempty"`
	// SecretKey is printed once for password-plus-secret files.
	SecretKey string `json:"secret_key,omitempty"`
}

// CheckProfile validates and normalizes profile fields sent to hubs.
func CheckProfile(p identity.Profile) (identity.Profile, error) {
	p.DisplayName = strings.TrimSpace(p.DisplayName)
	p.Email = strings.ToLower(strings.TrimSpace(p.Email))
	if p.DisplayName == "" || len(p.DisplayName) > 128 {
		return p, errors.New("a display name of up to 128 characters is required")
	}
	if p.Email == "" || !strings.Contains(p.Email, "@") || len(p.Email) > 254 {
		return p, errors.New("a valid email address is required; hubs use it as your login")
	}
	if len(p.Avatar) > 256<<10 {
		return p, errors.New("the avatar must be 256 KiB or smaller")
	}
	return p, nil
}

// Create makes a new identity on this device.
func (m *Manager) Create(opts CreateOptions) (*Created, error) {
	phrase, err := identity.NewPhrase()
	if err != nil {
		return nil, err
	}
	created, err := m.createFrom(phrase, opts)
	if err != nil {
		return nil, err
	}
	created.Phrase = phrase.String()
	return created, nil
}

// RestorePhrase recreates an identity from its recovery phrase. The hub list
// and device lists aren't in the phrase: hubs are re-added and the first
// device list pushed to each names only this device.
func (m *Manager) RestorePhrase(phraseText string, opts CreateOptions) (*Created, error) {
	phrase, err := identity.ParsePhrase(phraseText)
	if err != nil {
		return nil, err
	}
	return m.createFrom(phrase, opts)
}

func (m *Manager) createFrom(phrase identity.Phrase, opts CreateOptions) (*Created, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if _, err := os.Stat(m.filePath()); err == nil {
		return nil, ErrExists
	}
	profile, err := CheckProfile(opts.Profile)
	if err != nil {
		return nil, err
	}
	id := &identity.Identity{
		MasterSecret: phrase.MasterSecret(opts.Passphrase),
		Profile:      profile,
		Hubs:         []identity.HubMembership{},
		Rosters:      map[string]identity.Signed{},
		CreatedAt:    m.now().UTC().Truncate(time.Second),
	}
	created := &Created{}
	sealOpts := identity.SealOptions{Password: opts.Password, KDF: m.opts.KDF}
	if opts.UseSecretKey {
		sk, err := identity.NewSecretKey()
		if err != nil {
			return nil, err
		}
		sealOpts.SecretKey = &sk
		created.SecretKey = sk.String()
	}
	data, fk, err := identity.SealNew(id, sealOpts)
	if err != nil {
		id.Wipe()
		return nil, err
	}
	if err := m.ensureDevice(); err != nil {
		id.Wipe()
		fk.Wipe()
		return nil, err
	}
	if err := writeFileAtomic(m.filePath(), data); err != nil {
		id.Wipe()
		fk.Wipe()
		return nil, err
	}
	_ = os.Remove(m.unlockPath())
	m.setOpen(id, fk)
	return created, nil
}

// RestoreFile copies an identity file onto this device and unlocks it. Call
// PushRosters afterwards so every hub learns about this device.
func (m *Manager) RestoreFile(data []byte, password, secretKey string) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if _, err := os.Stat(m.filePath()); err == nil {
		return ErrExists
	}
	id, fk, err := unlockBytes(data, password, secretKey)
	if err != nil {
		return err
	}
	if err := m.ensureDevice(); err != nil {
		return err
	}
	if err := writeFileAtomic(m.filePath(), data); err != nil {
		return err
	}
	_ = os.Remove(m.unlockPath())
	m.setOpen(id, fk)
	return nil
}

func unlockBytes(data []byte, password, secretKey string) (*identity.Identity, *identity.FileKey, error) {
	var sk *identity.SecretKey
	if strings.TrimSpace(secretKey) != "" {
		k, err := identity.ParseSecretKey(secretKey)
		if err != nil {
			return nil, nil, err
		}
		sk = &k
	}
	return identity.Unlock(data, password, sk)
}

// Unlock opens the identity with its password (and secret key).
func (m *Manager) Unlock(password, secretKey string) error {
	data, err := os.ReadFile(m.filePath())
	if errors.Is(err, os.ErrNotExist) {
		return ErrNoIdentity
	}
	if err != nil {
		return err
	}
	id, fk, err := unlockBytes(data, password, secretKey)
	if err != nil {
		return err
	}
	if err := m.loadDevice(); err != nil {
		return err
	}
	m.setOpen(id, fk)
	return nil
}

// AutoUnlock opens the identity with the key kept in the OS secure store, if
// there is one. A stale key (the file was re-sealed elsewhere) is removed.
func (m *Manager) AutoUnlock() (bool, error) {
	raw, err := readProtected(m.unlockPath())
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer clear(raw)
	fk, err := identity.ParseFileKey(raw)
	if err != nil {
		_ = os.Remove(m.unlockPath())
		return false, err
	}
	data, err := os.ReadFile(m.filePath())
	if err != nil {
		return false, err
	}
	id, err := fk.Open(data)
	if err != nil {
		fk.Wipe()
		if errors.Is(err, identity.ErrKeyMismatch) || errors.Is(err, identity.ErrUnlock) {
			_ = os.Remove(m.unlockPath())
		}
		return false, err
	}
	if err := m.loadDevice(); err != nil {
		return false, err
	}
	m.setOpen(id, fk)
	return true, nil
}

// Lock wipes the identity from memory. A stored unlock key stays; use
// SetKeepUnlocked(false) to remove it.
func (m *Manager) Lock() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.id != nil {
		m.id.Wipe()
	}
	m.fk.Wipe()
	m.id, m.fk = nil, nil
}

func (m *Manager) setOpen(id *identity.Identity, fk *identity.FileKey) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.id != nil {
		m.id.Wipe()
	}
	m.fk.Wipe()
	m.id, m.fk = id, fk
}

// SetKeepUnlocked stores (or removes) the unlock key in the OS secure store.
func (m *Manager) SetKeepUnlocked(on bool) error {
	if !on {
		err := os.Remove(m.unlockPath())
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if !SecureStoreAvailable() {
		return errNoSecureStore
	}
	m.mu.Lock()
	if m.fk == nil {
		m.mu.Unlock()
		return ErrLocked
	}
	raw, err := m.fk.MarshalBinary()
	m.mu.Unlock()
	if err != nil {
		return err
	}
	defer clear(raw)
	return writeProtected(m.unlockPath(), raw, false)
}

// Export returns the identity file's bytes, for a backup copy.
func (m *Manager) Export() ([]byte, error) {
	data, err := os.ReadFile(m.filePath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoIdentity
	}
	return data, err
}

// UpdateProfile changes the default profile. Hubs already joined keep what
// they were sent.
func (m *Manager) UpdateProfile(p identity.Profile) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	p, err := CheckProfile(p)
	if err != nil {
		return err
	}
	return m.update(func(id *identity.Identity) error {
		id.Profile = p
		return nil
	})
}

// update changes the open identity and re-seals the file.
func (m *Manager) update(fn func(id *identity.Identity) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.id == nil {
		return ErrLocked
	}
	if err := fn(m.id); err != nil {
		return err
	}
	data, err := m.fk.Seal(m.id)
	if err != nil {
		return err
	}
	return writeFileAtomic(m.filePath(), data)
}

// --- Device secret ---

func (m *Manager) ensureDevice() error {
	if err := m.loadDevice(); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	d, err := identity.NewDeviceSecret()
	if err != nil {
		return err
	}
	if err := writeProtected(m.devicePath(), d[:], true); err != nil {
		return err
	}
	m.mu.Lock()
	m.dev = &d
	m.mu.Unlock()
	return nil
}

func (m *Manager) loadDevice() error {
	m.mu.Lock()
	if m.dev != nil {
		m.mu.Unlock()
		return nil
	}
	m.mu.Unlock()
	raw, err := readProtected(m.devicePath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return err
		}
		return fmt.Errorf("read device secret: %w", err)
	}
	defer clear(raw)
	if len(raw) != identity.SecretSize {
		return errors.New("device secret is malformed")
	}
	var d identity.DeviceSecret
	copy(d[:], raw)
	m.mu.Lock()
	m.dev = &d
	m.mu.Unlock()
	return nil
}

// keys returns the account and device keys for a hub, from the open identity.
func (m *Manager) keys(hubID string) (acct, dev ed25519.PrivateKey, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.id == nil {
		return nil, nil, ErrLocked
	}
	if m.dev == nil {
		return nil, nil, errors.New("this device has no device secret")
	}
	acct, err = m.id.MasterSecret.AccountKey(hubID, 0)
	if err != nil {
		return nil, nil, err
	}
	dev, err = m.dev.DeviceKey(hubID)
	return acct, dev, err
}

func (m *Manager) membership(hubID string) (identity.HubMembership, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.id == nil {
		return identity.HubMembership{}, false
	}
	for _, h := range m.id.Hubs {
		if h.HubID == hubID {
			return h, true
		}
	}
	return identity.HubMembership{}, false
}

// MembershipByURL returns the hub the identity joined at this address.
func (m *Manager) MembershipByURL(hubURL string) (HubMembership, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.id == nil {
		return HubMembership{}, false
	}
	for _, h := range m.id.Hubs {
		if h.URL == hubURL {
			return HubMembership{HubID: h.HubID, URL: h.URL, Name: h.Name, JoinedAt: h.JoinedAt, SeparateProfile: h.ProfileOverride != nil}, true
		}
	}
	return HubMembership{}, false
}
