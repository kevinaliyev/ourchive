package hubidentity

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"time"

	"github.com/ourchive/ourchive/internal/auth"
)

// Website sign-in with the app (design §10, "Website sign-in with the app"). The app asks for a
// one-time code over a session its device key opened, then opens the hub's /auth/app?code=… in the
// default browser, which redeems the code for a web session of its own. It is the reverse of the
// browser handoff in internal/handoff: the app starts it and the browser lands signed in.

const (
	// WebHandoffTTL is how long a web sign-in code stays usable.
	WebHandoffTTL = 60 * time.Second
	// maxWebHandoffs is how many unredeemed codes a member may have at once.
	maxWebHandoffs = 5
	// maxWebHandoffCode bounds what Redeem accepts before hashing (codes are 43 characters).
	maxWebHandoffCode = 128
)

// CodeIdentitySessionRequired is Error.Code when a web sign-in code is asked for over a session
// that no device key opened: a password, passkey or SSO session, or a browser that was itself
// signed in with a code. The app answers it by signing in with its key and asking again.
const CodeIdentitySessionRequired = "identity_session_required"

// SessionDevice says which device opened the session behind token, and whether that session was
// itself opened with a web sign-in code. deviceID is "" for sessions no device key opened.
func (s *Service) SessionDevice(ctx context.Context, token string) (userID, deviceID string, webHandoff bool, err error) {
	var dev sql.NullString
	var wh int
	err = s.store.DB.QueryRowContext(ctx, `SELECT user_id, device_id, web_handoff FROM sessions WHERE id IN (?, ?)`,
		auth.SessionKey(token), token).Scan(&userID, &dev, &wh)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, unauthorized("sign in first")
	}
	if err != nil {
		return "", "", false, err
	}
	return userID, dev.String, wh == 1, nil
}

// IssueWebHandoff makes a one-time web sign-in code for the member signed in with sessionToken.
// The session must have been opened by one of the member's devices that is still active (not
// revoked, its key not revoked, still in the device list). It returns the code, when it expires
// and the device it is for.
func (s *Service) IssueWebHandoff(ctx context.Context, sessionToken string) (string, time.Time, string, error) {
	userID, deviceID, fromHandoff, err := s.SessionDevice(ctx, sessionToken)
	if err != nil {
		return "", time.Time{}, "", err
	}
	if deviceID == "" || fromHandoff {
		return "", time.Time{}, "", &Error{
			Status: http.StatusForbidden,
			Msg:    "only the ourchive app, signed in with your identity, can sign a browser in",
			Code:   CodeIdentitySessionRequired,
		}
	}
	owner, err := s.activeDeviceOwner(ctx, deviceID)
	if errors.Is(err, ErrDeviceInactive) || (err == nil && owner != userID) {
		return "", time.Time{}, "", forbidden("this device has been revoked or removed from your device list, so it can't sign a browser in")
	}
	if err != nil {
		return "", time.Time{}, "", err
	}

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, "", err
	}
	code := base64.RawURLEncoding.EncodeToString(raw)
	now := s.now()
	exp := now.Add(WebHandoffTTL)
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM web_handoff_codes WHERE expires_at < ?`, now.Unix()); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM web_handoff_codes WHERE user_id = ?`, userID).Scan(&n); err != nil {
			return err
		}
		if n >= maxWebHandoffs {
			return fail(http.StatusTooManyRequests, "too many browser sign-ins are waiting; try again in a minute")
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO web_handoff_codes (code_hash, user_id, device_id, created_at, expires_at) VALUES (?, ?, ?, ?, ?)`,
			hashWebHandoff(code), userID, deviceID, s.nowStr(), exp.Unix())
		return err
	})
	if err != nil {
		return "", time.Time{}, "", err
	}
	return code, exp, deviceID, nil
}

// RedeemWebHandoff spends a web sign-in code and says who it signs in, and from which device. The
// code is gone after the first attempt, whatever the outcome. The device must still be active.
// Whether the member is disabled is checked when the session is created (auth.CreateSession).
func (s *Service) RedeemWebHandoff(ctx context.Context, code string) (*SignInResult, error) {
	if code == "" || len(code) > maxWebHandoffCode {
		return nil, unauthorized("this sign-in link is invalid; open it from the ourchive app again")
	}
	var userID, deviceID string
	var expires int64
	err := s.store.DB.QueryRowContext(ctx, `DELETE FROM web_handoff_codes WHERE code_hash = ? RETURNING user_id, device_id, expires_at`,
		hashWebHandoff(code)).Scan(&userID, &deviceID, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, unauthorized("this sign-in link was already used or is invalid; open it from the ourchive app again")
	}
	if err != nil {
		return nil, err
	}
	if s.now().Unix() > expires {
		return nil, unauthorized("this sign-in link has expired; open it from the ourchive app again")
	}
	owner, err := s.activeDeviceOwner(ctx, deviceID)
	if errors.Is(err, ErrDeviceInactive) || (err == nil && owner != userID) {
		return nil, forbidden("the device that sent this sign-in link has been revoked or removed from your device list")
	}
	if err != nil {
		return nil, err
	}
	return &SignInResult{UserID: userID, DeviceID: deviceID}, nil
}

// DiscardWebHandoff deletes a code without using it, for a redemption the hub refuses before
// looking (a link from another site). Unknown codes are ignored.
func (s *Service) DiscardWebHandoff(ctx context.Context, code string) {
	if code == "" || len(code) > maxWebHandoffCode {
		return
	}
	_, _ = s.store.DB.ExecContext(ctx, `DELETE FROM web_handoff_codes WHERE code_hash = ?`, hashWebHandoff(code))
}

// TagWebHandoffSession records that a browser session was opened with a code from deviceID:
// revoking the device ends it like the app's own sessions, and it can't ask for another code.
func (s *Service) TagWebHandoffSession(ctx context.Context, sessionID, deviceID string) error {
	_, err := s.store.DB.ExecContext(ctx, `UPDATE sessions SET device_id = ?, web_handoff = 1 WHERE id = ?`, deviceID, auth.SessionKey(sessionID))
	return err
}

func hashWebHandoff(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}
