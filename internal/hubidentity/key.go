// Package hubidentity is the hub side of Ourchive identities: the hub's own
// keypair and the key sign-in, join, link, roster, move and relink protocols
// (docs/identity-and-devices-design.md §8). Signature formats live in
// internal/identity; this package checks them against the hub database.
package hubidentity

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// LoadOrCreateKey reads the hub's Ed25519 key from path, or makes and saves a
// new one if the file doesn't exist. The file holds the base64 seed. Losing
// it changes the hub ID, so apps that pinned the old one will refuse the hub.
func LoadOrCreateKey(path string) (ed25519.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err == nil {
		seed, derr := base64.StdEncoding.DecodeString(strings.TrimSpace(string(data)))
		if derr != nil || len(seed) != ed25519.SeedSize {
			return nil, fmt.Errorf("hub identity key %s is malformed", path)
		}
		return ed25519.NewKeyFromSeed(seed), nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read hub identity key: %w", err)
	}
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		return nil, err
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create hub identity key directory: %w", err)
		}
	}
	// O_EXCL so two hubs starting on the same data dir can't both write a key.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return LoadOrCreateKey(path)
		}
		return nil, fmt.Errorf("create hub identity key: %w", err)
	}
	_, werr := f.WriteString(base64.StdEncoding.EncodeToString(seed) + "\n")
	cerr := f.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(path)
		return nil, fmt.Errorf("write hub identity key: %w", errors.Join(werr, cerr))
	}
	return ed25519.NewKeyFromSeed(seed), nil
}
