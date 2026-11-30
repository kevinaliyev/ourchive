package hubidentity

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ourchive/ourchive/internal/auth"
	"github.com/ourchive/ourchive/internal/db"
	"github.com/ourchive/ourchive/internal/identity"
)

const (
	// ChallengeTTL is how long a sign-in nonce stays usable.
	ChallengeTTL = 2 * time.Minute
	// ClockSkew is how far a signed sign-in timestamp may be from the hub's clock.
	ClockSkew = 2 * time.Minute
	// RelinkTTL is how long an admin re-link code stays usable.
	RelinkTTL = 7 * 24 * time.Hour
)

// Error is a protocol failure with the HTTP status the route should return.
type Error struct {
	Status int
	Msg    string
	// Code, when set, is a stable name for the failure that clients may act on.
	Code string
}

func (e *Error) Error() string { return e.Msg }

func fail(status int, msg string) error { return &Error{Status: status, Msg: msg} }

func badRequest(msg string) error   { return fail(http.StatusBadRequest, msg) }
func unauthorized(msg string) error { return fail(http.StatusUnauthorized, msg) }
func forbidden(msg string) error    { return fail(http.StatusForbidden, msg) }
func conflict(msg string) error     { return fail(http.StatusConflict, msg) }

// Service runs the identity protocols against the hub database.
type Service struct {
	store  *db.Store
	auth   *auth.Service
	hubID  string
	hubPub ed25519.PublicKey
	// Now is the clock; tests replace it.
	Now func() time.Time
	// DevicesChanged, when set, runs after anything that can revoke one of userID's devices (a
	// new device list, a revoked device or key, a move, a re-link), so the hub can close the live
	// tunnels of servers that may no longer connect.
	DevicesChanged func(ctx context.Context, userID string)
}

func (s *Service) devicesChanged(ctx context.Context, userID string) {
	if s.DevicesChanged != nil && userID != "" {
		s.DevicesChanged(ctx, userID)
	}
}

// New makes a Service for the hub whose key is hubKey.
func New(store *db.Store, authSvc *auth.Service, hubKey ed25519.PrivateKey) (*Service, error) {
	pub := hubKey.Public().(ed25519.PublicKey)
	id, err := identity.HubID(pub)
	if err != nil {
		return nil, err
	}
	return &Service{store: store, auth: authSvc, hubID: id, hubPub: pub, Now: time.Now}, nil
}

// HubID is this hub's ID.
func (s *Service) HubID() string { return s.hubID }

// HubPubkey is this hub's public key.
func (s *Service) HubPubkey() ed25519.PublicKey { return s.hubPub }

func (s *Service) now() time.Time { return s.Now().UTC() }

func (s *Service) nowStr() string { return s.now().Format(time.RFC3339) }

// dbtx is satisfied by *sql.DB and *sql.Tx.
type dbtx interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// --- Challenge and key sign-in (§8.2) ---

// Challenge issues a one-time nonce for key sign-in.
func (s *Service) Challenge(ctx context.Context) (string, time.Time, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, err
	}
	nonce := base64.RawURLEncoding.EncodeToString(raw)
	now := s.now()
	exp := now.Add(ChallengeTTL)
	if _, err := s.store.DB.ExecContext(ctx, `DELETE FROM identity_nonces WHERE expires_at < ?`, now.Unix()); err != nil {
		return "", time.Time{}, err
	}
	if _, err := s.store.DB.ExecContext(ctx, `INSERT INTO identity_nonces (nonce, expires_at) VALUES (?, ?)`, nonce, exp.Unix()); err != nil {
		return "", time.Time{}, err
	}
	return nonce, exp, nil
}

// consumeNonce deletes the nonce in one statement, so it can be used only once
// even when two requests race.
func (s *Service) consumeNonce(ctx context.Context, nonce string) error {
	if nonce == "" || len(nonce) > 64 {
		return unauthorized("challenge expired or already used")
	}
	res, err := s.store.DB.ExecContext(ctx, `DELETE FROM identity_nonces WHERE nonce = ? AND expires_at >= ?`, nonce, s.now().Unix())
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return unauthorized("challenge expired or already used")
	}
	return nil
}

// SignInRequest is the body of POST /api/identity/session.
type SignInRequest struct {
	Cert      identity.Signed `json:"cert"`
	Nonce     string          `json:"nonce"`
	Timestamp int64           `json:"ts"`  // unix seconds
	Sig       []byte          `json:"sig"` // device key over ActionMessage(signin, hub_id, nonce, ts)
}

// SignInResult names who signed in and from which device.
type SignInResult struct {
	UserID   string
	DeviceID string
}

// SignIn checks a key sign-in. The nonce is spent first, so a failed attempt
// can't be retried with it.
func (s *Service) SignIn(ctx context.Context, req SignInRequest) (*SignInResult, error) {
	if err := s.consumeNonce(ctx, req.Nonce); err != nil {
		return nil, err
	}
	ts := time.Unix(req.Timestamp, 0)
	if d := s.now().Sub(ts); d > ClockSkew || d < -ClockSkew {
		return nil, unauthorized("sign-in timestamp is too far from the hub's clock")
	}
	cert, err := identity.VerifyCert(req.Cert, s.hubID)
	if err != nil {
		return nil, unauthorized("device certificate is invalid")
	}
	if cert.Kind != identity.KindDevice {
		return nil, forbidden("server keys can't open sessions")
	}
	if err := identity.VerifyAction(cert.DevicePubkey, req.Sig, identity.ActionSignIn, s.hubID, req.Nonce, strconv.FormatInt(req.Timestamp, 10)); err != nil {
		return nil, unauthorized("sign-in signature is invalid")
	}
	key, err := activeKeyByPubkey(ctx, s.store.DB, cert.AccountPubkey)
	if err != nil {
		return nil, err
	}
	roster, err := s.latestRoster(ctx, s.store.DB, key.UserID)
	if err != nil {
		return nil, err
	}
	if roster == nil || roster.accountKeyID != key.ID || !roster.r.Contains(cert.DevicePubkey) {
		return nil, forbidden("this device isn't in your device list on this hub")
	}
	deviceID, err := s.upsertDevice(ctx, s.store.DB, key, cert, req.Cert, true)
	if err != nil {
		return nil, err
	}
	return &SignInResult{UserID: key.UserID, DeviceID: deviceID}, nil
}

// TagSession records which device opened a session, so revoking the device ends it.
func (s *Service) TagSession(ctx context.Context, sessionID, deviceID string) error {
	_, err := s.store.DB.ExecContext(ctx, `UPDATE sessions SET device_id = ? WHERE id = ?`, deviceID, auth.SessionKey(sessionID))
	return err
}

// --- Join, link and relink (§8.4, §8.5, §8.8) ---

// KeyBundle is what the app sends whenever it attaches an account key: a
// certificate for this device and a device list, both signed by the account key.
type KeyBundle struct {
	Cert   identity.Signed `json:"cert"`
	Roster identity.Signed `json:"roster"`
}

type checkedBundle struct {
	cert   *identity.Cert
	roster *identity.Roster
}

// check verifies the bundle: the certificate is for an app device, the device
// list is signed by the same account key and lists the device.
func (s *Service) check(b KeyBundle) (*checkedBundle, error) {
	cert, err := identity.VerifyCert(b.Cert, s.hubID)
	if err != nil {
		return nil, badRequest("device certificate is invalid")
	}
	if cert.Kind != identity.KindDevice {
		return nil, badRequest("only an app device can attach an account key")
	}
	roster, err := identity.VerifyRoster(b.Roster, s.hubID)
	if err != nil {
		return nil, badRequest("device list is invalid")
	}
	if !roster.AccountPubkey.Equal(cert.AccountPubkey) {
		return nil, badRequest("device list and certificate are signed by different keys")
	}
	if !roster.Contains(cert.DevicePubkey) {
		return nil, badRequest("device list doesn't include this device")
	}
	return &checkedBundle{cert: cert, roster: roster}, nil
}

// JoinRequest is the body of POST /api/identity/join.
type JoinRequest struct {
	KeyBundle
	Invite      string `json:"invite"`
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	Avatar      []byte `json:"avatar,omitempty"`
	// Sig is the account key over ActionMessage(join, hub_id, invite, email, display_name).
	Sig []byte `json:"sig"`
}

// Join creates a user from an invite and attaches the account key.
func (s *Service) Join(ctx context.Context, req JoinRequest) (*auth.User, *SignInResult, error) {
	b, err := s.check(req.KeyBundle)
	if err != nil {
		return nil, nil, err
	}
	if err := identity.VerifyAction(b.cert.AccountPubkey, req.Sig, identity.ActionJoin, s.hubID, req.Invite, req.Email, req.DisplayName); err != nil {
		return nil, nil, unauthorized("join signature is invalid")
	}
	if len(req.Avatar) > 0 {
		if _, err := auth.CheckAvatar(req.Avatar); err != nil {
			return nil, nil, badRequest(err.Error())
		}
	}
	var deviceID string
	u, _, err := s.auth.RedeemInviteForIdentity(ctx, req.Invite, req.Email, req.DisplayName, func(tx *sql.Tx, userID string) error {
		key, err := insertAccountKey(ctx, tx, userID, b.cert.AccountPubkey, 0, s.nowStr())
		if err != nil {
			return err
		}
		if err := s.storeRoster(ctx, tx, key, b.roster, req.Roster); err != nil {
			return err
		}
		if deviceID, err = s.upsertDevice(ctx, tx, key, b.cert, req.Cert, true); err != nil {
			return err
		}
		if len(req.Avatar) > 0 {
			return auth.SetAvatarTx(ctx, tx, userID, req.Avatar)
		}
		return nil
	})
	if err != nil {
		var pe *Error
		switch {
		case errors.As(err, &pe):
			return nil, nil, err
		case errors.Is(err, auth.ErrInvalidInvite):
			return nil, nil, forbidden(err.Error())
		case errors.Is(err, auth.ErrUserExists):
			return nil, nil, conflict("an account with this email already exists on this hub; sign in and link the app instead")
		default:
			return nil, nil, err
		}
	}
	return u, &SignInResult{UserID: u.ID, DeviceID: deviceID}, nil
}

// LinkRequest is the body of POST /api/identity/link.
type LinkRequest struct {
	KeyBundle
	// Sig is the account key over ActionMessage(link, hub_id, user_id).
	Sig []byte `json:"sig"`
}

// Link attaches an account key to the signed-in user, who has none yet. It is
// only reachable with a session the app opened itself (§8.5).
func (s *Service) Link(ctx context.Context, userID string, req LinkRequest) (*SignInResult, error) {
	b, err := s.check(req.KeyBundle)
	if err != nil {
		return nil, err
	}
	if err := identity.VerifyAction(b.cert.AccountPubkey, req.Sig, identity.ActionLink, s.hubID, userID); err != nil {
		return nil, unauthorized("link signature is invalid")
	}
	var res *SignInResult
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM account_keys WHERE user_id = ? AND revoked_at IS NULL`, userID).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return conflict("this account already has an app identity; use move or ask an admin for a re-link code")
		}
		key, err := insertAccountKey(ctx, tx, userID, b.cert.AccountPubkey, 0, s.nowStr())
		if err != nil {
			return err
		}
		if err := s.storeRoster(ctx, tx, key, b.roster, req.Roster); err != nil {
			return err
		}
		deviceID, err := s.upsertDevice(ctx, tx, key, b.cert, req.Cert, true)
		res = &SignInResult{UserID: userID, DeviceID: deviceID}
		return err
	})
	return res, err
}

// CreateRelinkCode makes a one-time code an admin gives to a member whose
// account key is lost. Redeeming it replaces every key on the account.
func (s *Service) CreateRelinkCode(ctx context.Context, userID, adminID string) (string, time.Time, error) {
	if _, err := s.auth.GetUserByID(ctx, userID); err != nil {
		return "", time.Time{}, fail(http.StatusNotFound, "user not found")
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, err
	}
	code := formatCode(raw)
	exp := s.now().Add(RelinkTTL)
	_, err := s.store.DB.ExecContext(ctx, `
		INSERT INTO relink_codes (id, code_hash, user_id, created_by, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?)
	`, uuid.NewString(), hashCode(code), userID, adminID, s.nowStr(), exp.Format(time.RFC3339))
	return code, exp, err
}

var codeEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

func formatCode(raw []byte) string {
	s := codeEncoding.EncodeToString(raw)
	var parts []string
	for i := 0; i < len(s); i += 5 {
		parts = append(parts, s[i:min(i+5, len(s))])
	}
	return strings.Join(parts, "-")
}

func normalizeCode(code string) string {
	return strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(code)))
}

func hashCode(code string) string {
	sum := sha256.Sum256([]byte(normalizeCode(code)))
	return hex.EncodeToString(sum[:])
}

// RelinkRequest is the body of POST /api/identity/relink.
type RelinkRequest struct {
	KeyBundle
	Code string `json:"code"`
	// Sig is the account key over ActionMessage(relink, hub_id, code).
	Sig []byte `json:"sig"`
}

// Relink redeems an admin re-link code: every key on the account is revoked,
// its devices are forgotten (revoked ones stay revoked), app sessions end, and
// the new key is attached.
func (s *Service) Relink(ctx context.Context, req RelinkRequest) (*SignInResult, error) {
	b, err := s.check(req.KeyBundle)
	if err != nil {
		return nil, err
	}
	if err := identity.VerifyAction(b.cert.AccountPubkey, req.Sig, identity.ActionRelink, s.hubID, req.Code); err != nil {
		return nil, unauthorized("re-link signature is invalid")
	}
	var res *SignInResult
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		var codeID, userID, expires string
		err := tx.QueryRowContext(ctx, `
			SELECT id, user_id, expires_at FROM relink_codes WHERE code_hash = ? AND used_at IS NULL
		`, hashCode(req.Code)).Scan(&codeID, &userID, &expires)
		if errors.Is(err, sql.ErrNoRows) {
			return forbidden("re-link code is invalid or already used")
		}
		if err != nil {
			return err
		}
		if t, perr := time.Parse(time.RFC3339, expires); perr != nil || s.now().After(t) {
			return forbidden("re-link code has expired")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE relink_codes SET used_at = ? WHERE id = ?`, s.nowStr(), codeID); err != nil {
			return err
		}
		deviceID, err := s.replaceKeys(ctx, tx, userID, "", b, req.KeyBundle)
		res = &SignInResult{UserID: userID, DeviceID: deviceID}
		return err
	})
	if err == nil {
		s.devicesChanged(ctx, res.UserID)
	}
	return res, err
}

// --- Roster updates (§8.6) ---

// PutRoster stores a newer device list. It needs no session: the account key's
// signature is the authority. App sessions of devices that were dropped end.
func (s *Service) PutRoster(ctx context.Context, signed identity.Signed) (*identity.Roster, error) {
	r, err := identity.VerifyRoster(signed, s.hubID)
	if err != nil {
		return nil, badRequest("device list is invalid")
	}
	var userID string
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		key, err := activeKeyByPubkey(ctx, tx, r.AccountPubkey)
		if err != nil {
			return err
		}
		if err := s.storeRoster(ctx, tx, key, r, signed); err != nil {
			return err
		}
		userID = key.UserID
		return endSessionsOfUnlistedDevices(ctx, tx, key.UserID, r)
	})
	if err != nil {
		return nil, err
	}
	s.devicesChanged(ctx, userID)
	return r, nil
}

// RosterRequest is the body of POST /api/identity/roster/latest.
type RosterRequest struct {
	AccountPubkey ed25519.PublicKey `json:"account_pubkey"`
	Timestamp     int64             `json:"ts"`  // unix seconds
	Sig           []byte            `json:"sig"` // account key over ActionMessage(roster-get, hub_id, ts)
}

// LatestRoster returns the newest device list the hub holds for an account key, so a device
// (one just restored, say) builds on it instead of replacing it. The account key's signature is
// the authority; nil means the hub has none for that key.
func (s *Service) LatestRoster(ctx context.Context, req RosterRequest) (*identity.Signed, error) {
	if len(req.AccountPubkey) != ed25519.PublicKeySize {
		return nil, badRequest("account_pubkey is invalid")
	}
	ts := time.Unix(req.Timestamp, 0)
	if d := s.now().Sub(ts); d > ClockSkew || d < -ClockSkew {
		return nil, unauthorized("timestamp is too far from the hub's clock")
	}
	if err := identity.VerifyAction(req.AccountPubkey, req.Sig, identity.ActionRosterGet, s.hubID, strconv.FormatInt(req.Timestamp, 10)); err != nil {
		return nil, unauthorized("signature is invalid")
	}
	key, err := activeKeyByPubkey(ctx, s.store.DB, req.AccountPubkey)
	if err != nil {
		return nil, err
	}
	var keyID string
	var blob []byte
	err = s.store.DB.QueryRowContext(ctx, `SELECT account_key_id, signed_blob FROM rosters WHERE user_id = ?`, key.UserID).Scan(&keyID, &blob)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && keyID != key.ID) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var signed identity.Signed
	if err := json.Unmarshal(blob, &signed); err != nil {
		return nil, err
	}
	return &signed, nil
}

// --- Move to a new identity (§8.7) ---

// MoveRequest is the body of POST /api/identity/move. The bundle is signed by
// the new key, which proves the mover holds it.
type MoveRequest struct {
	KeyBundle
	Statement identity.Signed `json:"statement"`
}

// Move replaces the account key named in a statement signed by the old key.
func (s *Service) Move(ctx context.Context, req MoveRequest) (*SignInResult, error) {
	m, err := identity.VerifyMove(req.Statement, s.hubID)
	if err != nil {
		return nil, badRequest("move statement is invalid")
	}
	b, err := s.check(req.KeyBundle)
	if err != nil {
		return nil, err
	}
	if !b.cert.AccountPubkey.Equal(m.NewAccountPubkey) {
		return nil, badRequest("certificate isn't signed by the new key named in the move")
	}
	var res *SignInResult
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		old, err := activeKeyByPubkey(ctx, tx, m.OldAccountPubkey)
		if err != nil {
			return err
		}
		deviceID, err := s.replaceKeys(ctx, tx, old.UserID, old.ID, b, req.KeyBundle)
		res = &SignInResult{UserID: old.UserID, DeviceID: deviceID}
		return err
	})
	if err == nil {
		s.devicesChanged(ctx, res.UserID)
	}
	return res, err
}

// replaceKeys attaches a new account key to userID and retires the old ones:
// onlyKeyID if set, otherwise every active key. Unrevoked devices of the
// retired keys are forgotten (they come back under the new key's device list)
// and app sessions end. Revoked devices stay revoked.
func (s *Service) replaceKeys(ctx context.Context, tx *sql.Tx, userID, onlyKeyID string, b *checkedBundle, raw KeyBundle) (string, error) {
	persona := 0
	q := `SELECT id, persona FROM account_keys WHERE user_id = ? AND revoked_at IS NULL`
	args := []any{userID}
	if onlyKeyID != "" {
		q += ` AND id = ?`
		args = append(args, onlyKeyID)
	}
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return "", err
	}
	var old []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id, &persona); err != nil {
			rows.Close()
			return "", err
		}
		old = append(old, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", err
	}

	key, err := insertAccountKey(ctx, tx, userID, b.cert.AccountPubkey, persona, s.nowStr())
	if err != nil {
		return "", err
	}
	for _, id := range old {
		if _, err := tx.ExecContext(ctx, `UPDATE account_keys SET revoked_at = ?, replaced_by = ? WHERE id = ?`, s.nowStr(), key.ID, id); err != nil {
			return "", err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM devices WHERE account_key_id = ? AND revoked_at IS NULL`, id); err != nil {
			return "", err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND device_id IS NOT NULL`, userID); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM rosters WHERE user_id = ?`, userID); err != nil {
		return "", err
	}
	if err := s.storeRoster(ctx, tx, key, b.roster, raw.Roster); err != nil {
		return "", err
	}
	return s.upsertDevice(ctx, tx, key, b.cert, raw.Cert, true)
}

// --- Admin actions (§8.8) ---

// KeyInfo describes an account key for the admin UI.
type KeyInfo struct {
	ID          string `json:"id"`
	Fingerprint string `json:"fingerprint"`
	Persona     int    `json:"persona"`
	CreatedAt   string `json:"created_at"`
	RevokedAt   string `json:"revoked_at,omitempty"`
	ReplacedBy  string `json:"replaced_by,omitempty"`
}

// DeviceInfo describes a device for the admin UI.
type DeviceInfo struct {
	ID           string `json:"id"`
	AccountKeyID string `json:"account_key_id"`
	Fingerprint  string `json:"fingerprint"`
	Kind         string `json:"kind"`
	Name         string `json:"name"`
	InRoster     bool   `json:"in_roster"`
	CreatedAt    string `json:"created_at"`
	LastSeenAt   string `json:"last_seen_at,omitempty"`
	RevokedAt    string `json:"revoked_at,omitempty"`
}

// UserIdentity is everything the hub knows about one user's keys and devices.
type UserIdentity struct {
	Keys          []KeyInfo    `json:"keys"`
	Devices       []DeviceInfo `json:"devices"`
	RosterVersion uint64       `json:"roster_version"`
}

// Fingerprint is a short, readable form of a public key: 16 base32 characters
// of its SHA-256, in groups of four.
func Fingerprint(pub []byte) string { return identity.Fingerprint(pub) }

// ForUser lists a user's account keys and devices.
func (s *Service) ForUser(ctx context.Context, userID string) (*UserIdentity, error) {
	out := &UserIdentity{Keys: []KeyInfo{}, Devices: []DeviceInfo{}}
	roster, err := s.latestRoster(ctx, s.store.DB, userID)
	if err != nil {
		return nil, err
	}
	if roster != nil {
		out.RosterVersion = roster.r.Version
	}
	rows, err := s.store.DB.QueryContext(ctx, `
		SELECT id, pubkey, persona, created_at, COALESCE(revoked_at, ''), COALESCE(replaced_by, '')
		FROM account_keys WHERE user_id = ? ORDER BY created_at
	`, userID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var k KeyInfo
		var pub []byte
		if err := rows.Scan(&k.ID, &pub, &k.Persona, &k.CreatedAt, &k.RevokedAt, &k.ReplacedBy); err != nil {
			rows.Close()
			return nil, err
		}
		k.Fingerprint = Fingerprint(pub)
		out.Keys = append(out.Keys, k)
	}
	rows.Close()
	rows, err = s.store.DB.QueryContext(ctx, `
		SELECT id, account_key_id, pubkey, kind, name, created_at, COALESCE(last_seen_at, ''), COALESCE(revoked_at, '')
		FROM devices WHERE user_id = ? ORDER BY created_at
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var d DeviceInfo
		var pub []byte
		if err := rows.Scan(&d.ID, &d.AccountKeyID, &pub, &d.Kind, &d.Name, &d.CreatedAt, &d.LastSeenAt, &d.RevokedAt); err != nil {
			return nil, err
		}
		d.Fingerprint = Fingerprint(pub)
		d.InRoster = roster != nil && roster.accountKeyID == d.AccountKeyID && roster.r.Contains(pub)
		out.Devices = append(out.Devices, d)
	}
	return out, rows.Err()
}

// Unlink revokes every active account key of userID, as the member asks from the hub's website:
// their app installs and servers stop signing in, and app sessions end. Password, passkey and
// other sign-ins stay.
func (s *Service) Unlink(ctx context.Context, userID string) (int, error) {
	rows, err := s.store.DB.QueryContext(ctx, `SELECT id FROM account_keys WHERE user_id = ? AND revoked_at IS NULL`, userID)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	_ = rows.Close()
	for _, id := range ids {
		if err := s.RevokeKey(ctx, userID, id); err != nil {
			return 0, err
		}
	}
	return len(ids), nil
}

// RevokeKey revokes one of a user's account keys and ends app sessions of its devices.
func (s *Service) RevokeKey(ctx context.Context, userID, keyID string) error {
	defer s.devicesChanged(ctx, userID)
	return s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE account_keys SET revoked_at = ? WHERE id = ? AND user_id = ? AND revoked_at IS NULL`, s.nowStr(), keyID, userID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fail(http.StatusNotFound, "active key not found")
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM sessions WHERE device_id IN (SELECT id FROM devices WHERE account_key_id = ?)`, keyID)
		return err
	})
}

// RevokeDevice revokes a device for good and ends its app sessions.
func (s *Service) RevokeDevice(ctx context.Context, userID, deviceID string) error {
	defer s.devicesChanged(ctx, userID)
	return s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE devices SET revoked_at = ? WHERE id = ? AND user_id = ? AND revoked_at IS NULL`, s.nowStr(), deviceID, userID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fail(http.StatusNotFound, "active device not found")
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM sessions WHERE device_id = ?`, deviceID)
		return err
	})
}

// --- Storage helpers ---

type accountKey struct {
	ID     string
	UserID string
}

func activeKeyByPubkey(ctx context.Context, q dbtx, pub ed25519.PublicKey) (*accountKey, error) {
	var k accountKey
	err := q.QueryRowContext(ctx, `SELECT id, user_id FROM account_keys WHERE pubkey = ? AND revoked_at IS NULL`, []byte(pub)).Scan(&k.ID, &k.UserID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, unauthorized("unknown or revoked account key")
	}
	if err != nil {
		return nil, err
	}
	return &k, nil
}

func insertAccountKey(ctx context.Context, tx *sql.Tx, userID string, pub ed25519.PublicKey, persona int, now string) (*accountKey, error) {
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM account_keys WHERE pubkey = ?`, []byte(pub)).Scan(&exists); err != nil {
		return nil, err
	}
	if exists > 0 {
		return nil, conflict("this account key is already in use on this hub")
	}
	k := &accountKey{ID: uuid.NewString(), UserID: userID}
	_, err := tx.ExecContext(ctx, `INSERT INTO account_keys (id, user_id, pubkey, persona, created_at) VALUES (?, ?, ?, ?, ?)`,
		k.ID, userID, []byte(pub), persona, now)
	return k, err
}

type storedRoster struct {
	accountKeyID string
	r            *identity.Roster
}

func (s *Service) latestRoster(ctx context.Context, q dbtx, userID string) (*storedRoster, error) {
	var keyID string
	var blob []byte
	err := q.QueryRowContext(ctx, `SELECT account_key_id, signed_blob FROM rosters WHERE user_id = ?`, userID).Scan(&keyID, &blob)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var signed identity.Signed
	if err := json.Unmarshal(blob, &signed); err != nil {
		return nil, err
	}
	r, err := identity.VerifyRoster(signed, s.hubID)
	if err != nil {
		return nil, err
	}
	return &storedRoster{accountKeyID: keyID, r: r}, nil
}

// storeRoster saves r if it is newer than the stored list for the same key.
func (s *Service) storeRoster(ctx context.Context, tx *sql.Tx, key *accountKey, r *identity.Roster, signed identity.Signed) error {
	prev, err := s.latestRoster(ctx, tx, key.UserID)
	if err != nil {
		return err
	}
	if prev != nil && prev.accountKeyID == key.ID && r.Version <= prev.r.Version {
		return conflict("device list is older than the one this hub has (version " + strconv.FormatUint(prev.r.Version, 10) + ")")
	}
	blob, err := json.Marshal(signed)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO rosters (user_id, account_key_id, version, signed_blob, received_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET account_key_id = excluded.account_key_id, version = excluded.version,
			signed_blob = excluded.signed_blob, received_at = excluded.received_at
	`, key.UserID, key.ID, int64(r.Version), blob, s.nowStr())
	return err
}

// upsertDevice records the device a certificate describes, refusing revoked
// devices and devices that belong to another user.
func (s *Service) upsertDevice(ctx context.Context, q dbtx, key *accountKey, cert *identity.Cert, signed identity.Signed, seen bool) (string, error) {
	certJSON, err := json.Marshal(signed)
	if err != nil {
		return "", err
	}
	var id, userID string
	var revoked sql.NullString
	err = q.QueryRowContext(ctx, `SELECT id, user_id, revoked_at FROM devices WHERE pubkey = ?`, []byte(cert.DevicePubkey)).Scan(&id, &userID, &revoked)
	var lastSeen any
	if seen {
		lastSeen = s.nowStr()
	}
	switch {
	case errors.Is(err, sql.ErrNoRows):
		id = uuid.NewString()
		_, err = q.ExecContext(ctx, `
			INSERT INTO devices (id, user_id, account_key_id, pubkey, kind, name, cert, created_at, last_seen_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, id, key.UserID, key.ID, []byte(cert.DevicePubkey), string(cert.Kind), cert.Name, certJSON, s.nowStr(), lastSeen)
		return id, err
	case err != nil:
		return "", err
	}
	if revoked.Valid {
		return "", forbidden("this device has been revoked")
	}
	if userID != key.UserID {
		return "", forbidden("this device belongs to another account")
	}
	_, err = q.ExecContext(ctx, `
		UPDATE devices SET account_key_id = ?, kind = ?, name = ?, cert = ?, last_seen_at = COALESCE(?, last_seen_at) WHERE id = ?
	`, key.ID, string(cert.Kind), cert.Name, certJSON, lastSeen, id)
	return id, err
}

func endSessionsOfUnlistedDevices(ctx context.Context, tx *sql.Tx, userID string, r *identity.Roster) error {
	rows, err := tx.QueryContext(ctx, `SELECT id, pubkey FROM devices WHERE user_id = ?`, userID)
	if err != nil {
		return err
	}
	var drop []string
	for rows.Next() {
		var id string
		var pub []byte
		if err := rows.Scan(&id, &pub); err != nil {
			rows.Close()
			return err
		}
		if !r.Contains(pub) {
			drop = append(drop, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range drop {
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE device_id = ?`, id); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) inTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.store.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}
