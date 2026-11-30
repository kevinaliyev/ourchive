package clientidentity

import (
	"github.com/ourchive/ourchive/internal/securestore"
)

// errNoSecureStore means this OS has no secure store the app can use yet.
var errNoSecureStore = securestore.ErrUnavailable

// writeProtected seals data with the OS secure store and writes it to path. Without a secure
// store it fails, unless plainOK, in which case the file is written owner-only.
func writeProtected(path string, data []byte, plainOK bool) error {
	return securestore.WriteFile(path, data, plainOK)
}

// readProtected reads a file written by writeProtected.
func readProtected(path string) ([]byte, error) { return securestore.ReadFile(path) }

// SecureStoreAvailable reports whether keep-unlocked can be offered here.
func SecureStoreAvailable() bool { return securestore.Available() }

func writeFileAtomic(path string, data []byte) error { return securestore.WriteFileAtomic(path, data) }
