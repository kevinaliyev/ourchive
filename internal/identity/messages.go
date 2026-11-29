package identity

import (
	"crypto/ed25519"
	"encoding/binary"
	"errors"
	"fmt"
	"time"
)

// Hub protocol actions signed with ActionMessage.
const (
	ActionSignIn = "signin" // device key: hub_id, nonce, unix seconds
	ActionJoin   = "join"   // account key: hub_id, invite, email, display_name
	ActionLink   = "link"   // account key: hub_id, user_id
	ActionRelink = "relink" // account key: hub_id, relink code
	// ActionPairCollect is signed by a server's device key to collect its certificate after
	// pairing: hub_id, pairing code (normalized), unix seconds.
	ActionPairCollect = "pair-collect"
	// ActionNodeEnroll is signed by a paired server's device key to add itself as a machine:
	// hub_id, unix seconds.
	ActionNodeEnroll = "node-enroll"
	// ActionNodeLink is signed by a machine's own key, certified as a server, to move an
	// already-enrolled machine onto key sign-in: hub_id, node_id, unix seconds.
	ActionNodeLink = "node-link"
	// ActionRosterGet is signed by an account key to read its latest device list from a hub:
	// hub_id, unix seconds.
	ActionRosterGet = "roster-get"
	// ActionTunnel is signed by a machine's key to open its tunnel: hub_id, node_id, unix seconds.
	ActionTunnel = "tunnel"
)

// ActionMessage builds the exact bytes a key signs for one hub protocol
// action: "ourchive/v1/action/<action>" ‖ 0x00, then the hub ID and each field
// as a 4-byte big-endian length followed by the bytes. Length prefixes make
// the encoding unambiguous whatever the fields contain.
func ActionMessage(action, hubID string, fields ...string) []byte {
	b := make([]byte, 0, 64)
	b = append(b, "ourchive/v1/action/"+action...)
	b = append(b, 0)
	for _, f := range append([]string{hubID}, fields...) {
		b = binary.BigEndian.AppendUint32(b, uint32(len(f)))
		b = append(b, f...)
	}
	return b
}

// SignAction signs ActionMessage(action, hubID, fields...) with key.
func SignAction(key ed25519.PrivateKey, action, hubID string, fields ...string) []byte {
	return ed25519.Sign(key, ActionMessage(action, hubID, fields...))
}

// VerifyAction checks a signature made by SignAction.
func VerifyAction(pub ed25519.PublicKey, sig []byte, action, hubID string, fields ...string) error {
	if len(pub) != ed25519.PublicKeySize || len(sig) != ed25519.SignatureSize {
		return ErrBadSignature
	}
	if !ed25519.Verify(pub, ActionMessage(action, hubID, fields...), sig) {
		return ErrBadSignature
	}
	return nil
}

const domainMove = "ourchive/v1/move"

// MoveStatement moves an account on one hub from an old account key to a new
// one. It is signed by the old key.
type MoveStatement struct {
	HubID            string            `json:"hub_id"`
	OldAccountPubkey ed25519.PublicKey `json:"old_account_pubkey"`
	NewAccountPubkey ed25519.PublicKey `json:"new_account_pubkey"`
	IssuedAt         time.Time         `json:"issued_at"`
}

func (m *MoveStatement) validate() error {
	if err := ValidateHubID(m.HubID); err != nil {
		return err
	}
	if len(m.OldAccountPubkey) != ed25519.PublicKeySize || len(m.NewAccountPubkey) != ed25519.PublicKeySize {
		return errors.New("identity: move statement has a malformed key")
	}
	if m.OldAccountPubkey.Equal(m.NewAccountPubkey) {
		return errors.New("identity: move statement names the same key twice")
	}
	if m.IssuedAt.IsZero() {
		return errors.New("identity: move statement has no issue time")
	}
	return nil
}

// SignMove signs a statement, with the old account key, that moves the account
// on hubID to newPub.
func SignMove(old ed25519.PrivateKey, hubID string, newPub ed25519.PublicKey, now time.Time) (Signed, error) {
	m := MoveStatement{
		HubID:            hubID,
		OldAccountPubkey: old.Public().(ed25519.PublicKey),
		NewAccountPubkey: newPub,
		IssuedAt:         now.UTC().Truncate(time.Second),
	}
	if err := m.validate(); err != nil {
		return Signed{}, err
	}
	return sign(domainMove, old, &m)
}

// VerifyMove checks the signature against the old key named inside and that
// the statement is for hubID. The caller checks that the old key is active.
func VerifyMove(s Signed, hubID string) (*MoveStatement, error) {
	var m MoveStatement
	if err := decodeStrict(s.Payload, &m); err != nil {
		return nil, fmt.Errorf("identity: malformed move statement: %w", err)
	}
	if err := m.validate(); err != nil {
		return nil, err
	}
	if err := verify(domainMove, m.OldAccountPubkey, s); err != nil {
		return nil, err
	}
	if m.HubID != hubID {
		return nil, ErrWrongHub
	}
	return &m, nil
}
