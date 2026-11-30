// Package securestore seals small secrets with the operating system's secure store for the
// current user: DPAPI on Windows. Other systems have none the app can use yet (the macOS Keychain
// and Secret Service need cgo or D-Bus code), so callers fall back to owner-only files there.
//
// The app's identity (device secret, keep-unlocked key) and the agent's node keys use it. Blobs
// are tied to this app with fixed DPAPI entropy, so another program's unprotect call without it
// can't open them.
package securestore

import (
	"errors"
	"os"
	"path/filepath"
)

// ErrUnavailable means this OS has no secure store the app can use yet.
var ErrUnavailable = errors.New("this computer has no secure store the app can use yet")

// Available reports whether Seal works on this OS.
func Available() bool { return available }

// Seal protects data for the current OS user.
func Seal(data []byte) ([]byte, error) { return protect(data) }

// Open undoes Seal. It fails for another user's blob, or one from another machine.
func Open(sealed []byte) ([]byte, error) { return unprotect(sealed) }

// plainPrefix marks a file written without a secure store.
const plainPrefix = "ourchive-plain-v1\n"

// WriteFile seals data and writes it to path atomically. Without a secure store it fails, unless
// plainOK, in which case the file is written owner-only with a marker.
func WriteFile(path string, data []byte, plainOK bool) error {
	sealed, err := protect(data)
	if errors.Is(err, ErrUnavailable) && plainOK {
		sealed, err = append([]byte(plainPrefix), data...), nil
	}
	if err != nil {
		return err
	}
	defer clear(sealed)
	return WriteFileAtomic(path, sealed)
}

// ReadFile reads a file written by WriteFile.
func ReadFile(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	if len(raw) >= len(plainPrefix) && string(raw[:len(plainPrefix)]) == plainPrefix {
		return append([]byte(nil), raw[len(plainPrefix):]...), nil
	}
	return unprotect(raw)
}

// WriteFileAtomic writes data to path through a temporary file in the same folder, owner-only.
func WriteFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}
