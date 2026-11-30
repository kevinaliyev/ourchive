package securestore

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSealRoundTrip(t *testing.T) {
	secret := []byte("node key bytes")
	sealed, err := Seal(secret)
	if !Available() {
		if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("Seal without a store = %v, want ErrUnavailable", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, secret) {
		t.Fatal("sealed blob holds the secret in the clear")
	}
	got, err := Open(sealed)
	if err != nil || !bytes.Equal(got, secret) {
		t.Fatalf("Open = %q, %v", got, err)
	}
	if _, err := Open(append([]byte{1}, sealed...)); err == nil {
		t.Fatal("a damaged blob opened")
	}
}

func TestFileFallsBackToPlainOnlyWhenAllowed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x.secret")
	secret := []byte("0123456789abcdef")
	if err := WriteFile(path, secret, true); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if Available() == bytes.Contains(raw, secret) {
		t.Fatalf("store available = %v, but file in the clear = %v", Available(), bytes.Contains(raw, secret))
	}
	got, err := ReadFile(path)
	if err != nil || !bytes.Equal(got, secret) {
		t.Fatalf("ReadFile = %q, %v", got, err)
	}
	if !Available() {
		if err := WriteFile(filepath.Join(dir, "y"), secret, false); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("WriteFile without plainOK = %v", err)
		}
	}
}
