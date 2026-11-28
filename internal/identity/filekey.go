package identity

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
)

// FileKey is the key derived from an identity file's password (and secret
// key), together with the header it belongs to. It opens and re-seals that
// file without running Argon2id again, which is what "keep unlocked on this
// device" stores in the OS secure store. It never holds the password.
type FileKey struct {
	h   fileHeader
	key []byte
}

// Unlock opens identity file bytes and also returns the derived FileKey.
func Unlock(data []byte, password string, sk *SecretKey) (*Identity, *FileKey, error) {
	h, ad, rest, err := parseFile(data)
	if err != nil {
		return nil, nil, err
	}
	if h.Mode == ModePasswordSecret && sk == nil {
		return nil, nil, ErrNeedSecretKey
	}
	key := fileKey(&h, password, sk)
	id, err := openWithKey(ad, rest, key)
	if err != nil {
		clear(key)
		return nil, nil, err
	}
	return id, &FileKey{h: h, key: key}, nil
}

// SealNew writes a new identity file and returns its FileKey.
func SealNew(id *Identity, opts SealOptions) ([]byte, *FileKey, error) {
	data, err := Seal(id, opts)
	if err != nil {
		return nil, nil, err
	}
	_, fk, err := Unlock(data, opts.Password, opts.SecretKey)
	if err != nil {
		return nil, nil, err
	}
	return data, fk, nil
}

// ErrKeyMismatch means the FileKey belongs to a different identity file (for
// example one re-sealed with a new password on another device).
var ErrKeyMismatch = errors.New("identity: the saved unlock key doesn't match this identity file")

// Open decrypts data, which must have been sealed with this key.
func (k *FileKey) Open(data []byte) (*Identity, error) {
	h, ad, rest, err := parseFile(data)
	if err != nil {
		return nil, err
	}
	if !k.sameHeader(&h) {
		return nil, ErrKeyMismatch
	}
	return openWithKey(ad, rest, k.key)
}

// Seal writes id under the same password, salt and parameters, with a fresh nonce.
func (k *FileKey) Seal(id *Identity) ([]byte, error) {
	if len(k.key) == 0 {
		return nil, errors.New("identity: file key has been wiped")
	}
	return sealWithKey(rand.Reader, &k.h, k.key, id)
}

// Mode is the unlock mode of the file this key belongs to.
func (k *FileKey) Mode() FileMode { return k.h.Mode }

// Wipe zeroes the key.
func (k *FileKey) Wipe() {
	if k != nil {
		clear(k.key)
		k.key = nil
	}
}

func (k *FileKey) sameHeader(h *fileHeader) bool {
	return h.KDF == k.h.KDF && bytes.Equal(h.Salt, k.h.Salt) && h.KDFParams == k.h.KDFParams && h.Mode == k.h.Mode
}

type fileKeyJSON struct {
	Header fileHeader `json:"header"`
	Key    []byte     `json:"key"`
}

// MarshalBinary encodes the key for the OS secure store. The result is as
// sensitive as the identity itself; never write it anywhere unprotected.
func (k *FileKey) MarshalBinary() ([]byte, error) {
	return json.Marshal(fileKeyJSON{Header: k.h, Key: k.key})
}

// ParseFileKey decodes MarshalBinary output.
func ParseFileKey(data []byte) (*FileKey, error) {
	var v fileKeyJSON
	if err := decodeStrict(data, &v); err != nil {
		return nil, errors.New("identity: malformed unlock key")
	}
	if len(v.Key) != 32 || v.Header.KDF != "argon2id" || len(v.Header.Salt) != saltSize {
		return nil, errors.New("identity: malformed unlock key")
	}
	return &FileKey{h: v.Header, key: v.Key}, nil
}
