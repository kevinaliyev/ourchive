package hubidentity

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/ourchive/ourchive/internal/identity"
)

// ServerProof is how a paired server proves itself when it adds itself as a machine: its server
// certificate, and its device key's signature over ActionMessage("node-enroll", hub_id, ts).
type ServerProof struct {
	Cert      identity.Signed `json:"cert"`
	Timestamp int64           `json:"ts"`  // unix seconds
	Sig       []byte          `json:"sig"` // device key
}

// CheckedServer is a server whose proof checked out.
type CheckedServer struct {
	UserID   string
	DeviceID string
	Pubkey   ed25519.PublicKey
	Name     string
}

// CheckServer verifies a server's proof: a valid server certificate from an active account key,
// listed in that account's latest device list, not revoked, signed within the clock skew.
//
// A replayed proof can only re-add the same server's own machine (see tunnel.EnrollServerNode),
// and the tunnel still needs the device key, so replay gains an attacker nothing.
func (s *Service) CheckServer(ctx context.Context, p ServerProof) (*CheckedServer, error) {
	return s.checkServer(ctx, p, identity.ActionNodeEnroll)
}

// CheckNodeLink verifies the proof for moving an enrolled machine onto key sign-in: the same
// checks as CheckServer, with the signature over ActionMessage("node-link", hub_id, node_id, ts).
// The caller must still check that the certified key is the machine's own key.
func (s *Service) CheckNodeLink(ctx context.Context, p ServerProof, nodeID string) (*CheckedServer, error) {
	if nodeID == "" {
		return nil, badRequest("node_id is required")
	}
	return s.checkServer(ctx, p, identity.ActionNodeLink, nodeID)
}

// checkServer checks a server proof whose signature covers hub_id, parts, then ts.
func (s *Service) checkServer(ctx context.Context, p ServerProof, action string, parts ...string) (*CheckedServer, error) {
	ts := time.Unix(p.Timestamp, 0)
	if d := s.now().Sub(ts); d > ClockSkew || d < -ClockSkew {
		return nil, unauthorized("timestamp is too far from the hub's clock")
	}
	cert, err := identity.VerifyCert(p.Cert, s.hubID)
	if err != nil {
		return nil, unauthorized("server certificate is invalid")
	}
	if cert.Kind != identity.KindServer {
		return nil, forbidden("only a paired server can add itself as a machine")
	}
	fields := append(append([]string{}, parts...), strconv.FormatInt(p.Timestamp, 10))
	if err := identity.VerifyAction(cert.DevicePubkey, p.Sig, action, s.hubID, fields...); err != nil {
		return nil, unauthorized("signature is invalid")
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
		return nil, forbidden("this server isn't in its owner's device list on this hub")
	}
	deviceID, err := s.upsertDevice(ctx, s.store.DB, key, cert, p.Cert, true)
	if err != nil {
		return nil, err
	}
	return &CheckedServer{UserID: key.UserID, DeviceID: deviceID, Pubkey: cert.DevicePubkey, Name: cert.Name}, nil
}

// ErrDeviceInactive means a device was revoked, its account key was revoked, or it was dropped
// from its owner's latest device list.
var ErrDeviceInactive = errors.New("device revoked")

// DeviceActive reports whether a device may still act for its owner: not revoked, its account key
// active, and listed in the owner's latest device list. The tunnel checks it for machines that
// belong to a paired server.
func (s *Service) DeviceActive(ctx context.Context, deviceID string) error {
	_, err := s.activeDeviceOwner(ctx, deviceID)
	return err
}

// activeDeviceOwner is DeviceActive that also returns the device's owner.
func (s *Service) activeDeviceOwner(ctx context.Context, deviceID string) (string, error) {
	var userID, keyID string
	var pub []byte
	var revoked sql.NullString
	err := s.store.DB.QueryRowContext(ctx, `SELECT user_id, account_key_id, pubkey, revoked_at FROM devices WHERE id = ?`, deviceID).
		Scan(&userID, &keyID, &pub, &revoked)
	if errors.Is(err, sql.ErrNoRows) || revoked.Valid {
		return "", ErrDeviceInactive
	}
	if err != nil {
		return "", err
	}
	var keyRevoked sql.NullString
	if err := s.store.DB.QueryRowContext(ctx, `SELECT revoked_at FROM account_keys WHERE id = ?`, keyID).Scan(&keyRevoked); err != nil || keyRevoked.Valid {
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
		return "", ErrDeviceInactive
	}
	roster, err := s.latestRoster(ctx, s.store.DB, userID)
	if err != nil {
		return "", err
	}
	if roster == nil || !roster.r.Contains(ed25519.PublicKey(pub)) {
		return "", ErrDeviceInactive
	}
	return userID, nil
}
