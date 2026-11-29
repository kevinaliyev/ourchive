package hubidentity

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ourchive/ourchive/internal/identity"
)

// PairingTTL is how long a server's pairing code stays valid.
const PairingTTL = 10 * time.Minute

// PairingStart is the body of POST /api/identity/pairing, sent by a headless server.
type PairingStart struct {
	DevicePubkey ed25519.PublicKey `json:"device_pubkey"`
	Name         string            `json:"name"`
}

// PendingPairing is what the owner's app sees when it looks a code up.
type PendingPairing struct {
	Name         string            `json:"name"`
	DevicePubkey ed25519.PublicKey `json:"device_pubkey"`
	Fingerprint  string            `json:"fingerprint"`
	ExpiresAt    time.Time         `json:"expires_at"`
}

// PairingComplete is the body of POST /api/identity/pairing/{code}/complete: a server
// certificate for the pairing's key and a device list that names it.
type PairingComplete struct {
	Cert   identity.Signed `json:"cert"`
	Roster identity.Signed `json:"roster"`
}

// PairingCollect is the body of POST /api/identity/pairing/{code}/collect.
type PairingCollect struct {
	Unix int64 `json:"ts"`
	// Sig is the server's device key over ActionMessage(pair-collect, hub_id, code, ts).
	Sig []byte `json:"sig"`
}

// StartPairing records a server's device key and returns the code its owner types into the app.
func (s *Service) StartPairing(ctx context.Context, req PairingStart) (string, time.Time, error) {
	if len(req.DevicePubkey) != ed25519.PublicKeySize {
		return "", time.Time{}, badRequest("device_pubkey must be an Ed25519 public key")
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || len(name) > 64 {
		return "", time.Time{}, badRequest("name must be 1-64 characters")
	}
	var revoked sql.NullString
	err := s.store.DB.QueryRowContext(ctx, `SELECT revoked_at FROM devices WHERE pubkey = ?`, []byte(req.DevicePubkey)).Scan(&revoked)
	if err == nil && revoked.Valid {
		return "", time.Time{}, forbidden("this device has been revoked")
	}
	raw := make([]byte, 6)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, err
	}
	code := formatCode(raw)
	now := s.now()
	expires := now.Add(PairingTTL)
	_, err = s.store.DB.ExecContext(ctx, `
		INSERT INTO pairings (code_hash, device_pubkey, name, created_at, expires_at) VALUES (?, ?, ?, ?, ?)
	`, hashCode(code), []byte(req.DevicePubkey), name, now.Format(time.RFC3339), expires.Format(time.RFC3339))
	if err != nil {
		return "", time.Time{}, err
	}
	return code, expires, nil
}

type pairingRow struct {
	pub       ed25519.PublicKey
	name      string
	expires   time.Time
	cert      sql.NullString
	completed bool
}

func (s *Service) pairing(ctx context.Context, q dbtx, code string) (*pairingRow, error) {
	var p pairingRow
	var pub []byte
	var expires string
	var completed sql.NullString
	err := q.QueryRowContext(ctx, `SELECT device_pubkey, name, expires_at, cert, completed_at FROM pairings WHERE code_hash = ?`,
		hashCode(code)).Scan(&pub, &p.name, &expires, &p.cert, &completed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fail(http.StatusNotFound, "no pairing with that code")
	}
	if err != nil {
		return nil, err
	}
	p.pub = ed25519.PublicKey(pub)
	p.expires, _ = time.Parse(time.RFC3339, expires)
	p.completed = completed.Valid
	if s.now().After(p.expires) {
		return nil, fail(http.StatusGone, "this pairing code has expired; start pairing on the server again")
	}
	return &p, nil
}

// LookupPairing shows a signed-in member which server a code belongs to, before they approve it.
func (s *Service) LookupPairing(ctx context.Context, code string) (*PendingPairing, error) {
	p, err := s.pairing(ctx, s.store.DB, code)
	if err != nil {
		return nil, err
	}
	if p.completed {
		return nil, conflict("this pairing code has already been used")
	}
	return &PendingPairing{Name: p.name, DevicePubkey: p.pub, Fingerprint: Fingerprint(p.pub), ExpiresAt: p.expires}, nil
}

// CompletePairing accepts the owner's server certificate and device list for a code. The account
// key that signed them must be one of userID's active keys, the certificate must be a server
// certificate for the pairing's key, and the device list must name that key as a server.
func (s *Service) CompletePairing(ctx context.Context, userID, code string, req PairingComplete) error {
	cert, err := identity.VerifyCert(req.Cert, s.hubID)
	if err != nil {
		return badRequest("server certificate is invalid")
	}
	roster, err := identity.VerifyRoster(req.Roster, s.hubID)
	if err != nil {
		return badRequest("device list is invalid")
	}
	if cert.Kind != identity.KindServer {
		return badRequest("pairing needs a server certificate")
	}
	if !cert.AccountPubkey.Equal(roster.AccountPubkey) {
		return badRequest("certificate and device list are signed by different keys")
	}
	if d := roster.Device(cert.DevicePubkey); d == nil || d.Kind != identity.KindServer {
		return badRequest("the device list must name the server")
	}
	// The new device list may also leave devices out.
	defer s.devicesChanged(ctx, userID)
	return s.inTx(ctx, func(tx *sql.Tx) error {
		p, err := s.pairing(ctx, tx, code)
		if err != nil {
			return err
		}
		if p.completed {
			return conflict("this pairing code has already been used")
		}
		if !p.pub.Equal(cert.DevicePubkey) {
			return badRequest("the certificate is for a different server key")
		}
		key, err := activeKeyByPubkey(ctx, tx, cert.AccountPubkey)
		if err != nil {
			return err
		}
		if key.UserID != userID {
			return forbidden("that key belongs to another account")
		}
		if err := s.storeRoster(ctx, tx, key, roster, req.Roster); err != nil {
			return err
		}
		if _, err := s.upsertDevice(ctx, tx, key, cert, req.Cert, false); err != nil {
			return err
		}
		if err := endSessionsOfUnlistedDevices(ctx, tx, key.UserID, roster); err != nil {
			return err
		}
		certJSON, err := json.Marshal(req.Cert)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE pairings SET user_id = ?, cert = ?, completed_at = ? WHERE code_hash = ?`,
			userID, string(certJSON), s.nowStr(), hashCode(code))
		return err
	})
}

// CollectPairing hands a server its certificate once the owner has approved the code. The server
// proves it holds the paired key. ready is false while the owner hasn't approved yet.
func (s *Service) CollectPairing(ctx context.Context, code string, req PairingCollect) (cert identity.Signed, ready bool, err error) {
	p, err := s.pairing(ctx, s.store.DB, code)
	if err != nil {
		return cert, false, err
	}
	ts := time.Unix(req.Unix, 0)
	if d := s.now().Sub(ts); d > ClockSkew || d < -ClockSkew {
		return cert, false, unauthorized("the server's clock is off by more than 2 minutes")
	}
	if err := identity.VerifyAction(p.pub, req.Sig, identity.ActionPairCollect, s.hubID, normalizeCode(code), strconv.FormatInt(req.Unix, 10)); err != nil {
		return cert, false, unauthorized("signature does not match the paired key")
	}
	if !p.completed || !p.cert.Valid {
		return cert, false, nil
	}
	if err := json.Unmarshal([]byte(p.cert.String), &cert); err != nil {
		return cert, false, err
	}
	_, _ = s.store.DB.ExecContext(ctx, `UPDATE pairings SET collected_at = COALESCE(collected_at, ?) WHERE code_hash = ?`, s.nowStr(), hashCode(code))
	return cert, true, nil
}
