//go:build !windows

package clientidentity

// The macOS Keychain and Secret Service arrive with the background service (phase 4).
const secureStoreAvailable = false

func protect([]byte) ([]byte, error)   { return nil, errNoSecureStore }
func unprotect([]byte) ([]byte, error) { return nil, errNoSecureStore }
