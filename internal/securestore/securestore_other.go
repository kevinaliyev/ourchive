//go:build !windows

package securestore

// The macOS Keychain and Secret Service are still to come (design §15, phase 7).
const available = false

func protect([]byte) ([]byte, error)   { return nil, ErrUnavailable }
func unprotect([]byte) ([]byte, error) { return nil, ErrUnavailable }
