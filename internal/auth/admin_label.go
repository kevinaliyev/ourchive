package auth

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
)

// MaxAdminLabelLength caps the admin-only member label, in bytes.
const MaxAdminLabelLength = 200

// SetAdminLabel stores the admin-only label for a user.
func (s *Service) SetAdminLabel(ctx context.Context, userID, label string) error {
	label = strings.TrimSpace(label)
	if len(label) > MaxAdminLabelLength {
		return errors.New("label is too long")
	}
	res, err := s.store.DB.ExecContext(ctx, `UPDATE users SET admin_label = ? WHERE id = ?`, label, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// MaxAvatarBytes caps an uploaded avatar.
const MaxAvatarBytes = 256 << 10

var allowedAvatarTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true}

// CheckAvatar returns the sniffed content type of an avatar image, or an error
// if it is too large or not a PNG, JPEG, GIF or WebP image.
func CheckAvatar(data []byte) (string, error) {
	if len(data) > MaxAvatarBytes {
		return "", errors.New("avatar is larger than 256 KiB")
	}
	ct := http.DetectContentType(data)
	if !allowedAvatarTypes[ct] {
		return "", errors.New("avatar must be a PNG, JPEG, GIF or WebP image")
	}
	return ct, nil
}

// SetAvatarTx stores an avatar inside an existing transaction. An empty avatar clears it.
func SetAvatarTx(ctx context.Context, tx *sql.Tx, userID string, data []byte) error {
	ct := ""
	if len(data) > 0 {
		var err error
		if ct, err = CheckAvatar(data); err != nil {
			return err
		}
	} else {
		data = nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE users SET avatar = ?, avatar_type = ? WHERE id = ?`, data, ct, userID)
	return err
}

// Avatar returns a user's avatar and its content type, or ErrNotFound.
func (s *Service) Avatar(ctx context.Context, userID string) ([]byte, string, error) {
	var data []byte
	var ct string
	err := s.store.DB.QueryRowContext(ctx, `SELECT avatar, avatar_type FROM users WHERE id = ?`, userID).Scan(&data, &ct)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && len(data) == 0) {
		return nil, "", ErrNotFound
	}
	return data, ct, err
}
