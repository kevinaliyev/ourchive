package clientidentity

import (
	"errors"
	"os"
	"path/filepath"
)

// errNoSecureStore means this OS has no secure store the app can use yet.
var errNoSecureStore = errors.New("this computer has no secure store the app can use yet")

// writeProtected seals data with the OS secure store and writes it to path.
// Without a secure store it fails, unless plainOK, in which case the file is
// written owner-only.
func writeProtected(path string, data []byte, plainOK bool) error {
	sealed, err := protect(data)
	if errors.Is(err, errNoSecureStore) && plainOK {
		sealed, err = append([]byte(plainPrefix), data...), nil
	}
	if err != nil {
		return err
	}
	defer clear(sealed)
	return writeFileAtomic(path, sealed)
}

// readProtected reads a file written by writeProtected.
func readProtected(path string) ([]byte, error) {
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

// plainPrefix marks a file written without a secure store.
const plainPrefix = "ourchive-plain-v1\n"

// SecureStoreAvailable reports whether keep-unlocked can be offered here.
func SecureStoreAvailable() bool { return secureStoreAvailable }

func writeFileAtomic(path string, data []byte) error {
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
