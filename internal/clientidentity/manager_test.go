package clientidentity

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ourchive/ourchive/internal/identity"
)

var fastKDF = &identity.KDFParams{Memory: 64, Time: 1, Threads: 1}

func newTestManager(t *testing.T, dir string) *Manager {
	t.Helper()
	m, err := New(Options{Dir: dir, DeviceName: "test-pc", KDF: fastKDF})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

var ada = identity.Profile{DisplayName: "Ada", Email: "Ada@Example.com"}

func TestCreateLockUnlock(t *testing.T) {
	dir := t.TempDir()
	m := newTestManager(t, dir)
	if m.Status().State != StateNone {
		t.Fatal("new device should have no identity")
	}
	if _, err := m.Create(CreateOptions{Profile: identity.Profile{DisplayName: "Ada"}, Password: "correct horse battery"}); err == nil {
		t.Fatal("identity without email accepted")
	}
	created, err := m.Create(CreateOptions{Profile: ada, Password: "correct horse battery"})
	if err != nil {
		t.Fatal(err)
	}
	if len(strings.Fields(created.Phrase)) != 24 || created.SecretKey != "" {
		t.Fatalf("created = %+v", created)
	}
	st := m.Status()
	if st.State != StateUnlocked || st.Profile.Email != "ada@example.com" || st.Mode != identity.ModePassword {
		t.Fatalf("status = %+v", st)
	}
	if _, err := m.Create(CreateOptions{Profile: ada, Password: "correct horse battery"}); !errors.Is(err, ErrExists) {
		t.Fatalf("second create: %v", err)
	}

	m.Lock()
	if m.Status().State != StateLocked || m.Status().Profile != nil {
		t.Fatal("locked status must not show the profile")
	}
	if err := m.Unlock("wrong password!", ""); !errors.Is(err, identity.ErrUnlock) {
		t.Fatalf("wrong password: %v", err)
	}
	if err := m.Unlock("correct horse battery", ""); err != nil {
		t.Fatal(err)
	}

	// A fresh Manager on the same directory (an app restart) sees the identity, locked.
	m2 := newTestManager(t, dir)
	if m2.Status().State != StateLocked {
		t.Fatal("restart should find the identity locked")
	}
	if ok, err := m2.AutoUnlock(); ok || err != nil {
		t.Fatalf("auto unlock without a stored key: %v %v", ok, err)
	}
}

func TestKeepUnlocked(t *testing.T) {
	if !SecureStoreAvailable() {
		t.Skip("no secure store on this OS")
	}
	dir := t.TempDir()
	m := newTestManager(t, dir)
	if _, err := m.Create(CreateOptions{Profile: ada, Password: "correct horse battery"}); err != nil {
		t.Fatal(err)
	}
	if err := m.SetKeepUnlocked(true); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "unlock.key"))
	if bytes.Contains(raw, []byte("argon2id")) {
		t.Fatal("unlock key must be sealed by the secure store, not stored plain")
	}
	// Changes saved after keep-unlocked was turned on still open with the stored key.
	if err := m.UpdateProfile(identity.Profile{DisplayName: "Ada L.", Email: "ada@example.com"}); err != nil {
		t.Fatal(err)
	}
	m2 := newTestManager(t, dir)
	if ok, err := m2.AutoUnlock(); !ok || err != nil {
		t.Fatalf("auto unlock: %v %v", ok, err)
	}
	if m2.Status().Profile.DisplayName != "Ada L." {
		t.Fatal("auto unlock opened stale data")
	}
	if err := m2.SetKeepUnlocked(false); err != nil {
		t.Fatal(err)
	}
	if ok, _ := newTestManager(t, dir).AutoUnlock(); ok {
		t.Fatal("turning keep-unlocked off must remove the stored key")
	}
}

func TestDeviceSecretIsProtected(t *testing.T) {
	dir := t.TempDir()
	m := newTestManager(t, dir)
	if _, err := m.Create(CreateOptions{Profile: ada, Password: "correct horse battery"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "device.secret"))
	if err != nil {
		t.Fatal(err)
	}
	if SecureStoreAvailable() && bytes.HasPrefix(raw, []byte("ourchive-plain-v1")) {
		t.Fatal("device secret stored in the clear despite a secure store")
	}
	const hub = "aaaaaaaaaaaaaaaaaaaaaaaaaa"
	want, err := m.devicePub(context.Background(), hub)
	if err != nil {
		t.Fatal(err)
	}
	// Restarting keeps the same device secret.
	m2 := newTestManager(t, dir)
	if err := m2.Unlock("correct horse battery", ""); err != nil {
		t.Fatal(err)
	}
	if got, err := m2.devicePub(context.Background(), hub); err != nil || !got.Equal(want) {
		t.Fatalf("device key changed across restarts (%v)", err)
	}
}

func TestRestore(t *testing.T) {
	a := newTestManager(t, t.TempDir())
	created, err := a.Create(CreateOptions{Profile: ada, Password: "pw", UseSecretKey: true, Passphrase: "extra"})
	if err != nil {
		t.Fatal(err)
	}
	if created.SecretKey == "" || a.Status().Mode != identity.ModePasswordSecret {
		t.Fatalf("secret-key mode: %+v", created)
	}
	file, _ := a.Export()
	hub := "aaaaaaaaaaaaaaaaaaaaaaaaaa"
	wantKey, _ := a.accountKey(hub)

	// From the file on a second device: same identity, new device secret.
	b := newTestManager(t, t.TempDir())
	if err := b.RestoreFile(file, "pw", ""); !errors.Is(err, identity.ErrNeedSecretKey) {
		t.Fatalf("restore without secret key: %v", err)
	}
	if err := b.RestoreFile(file, "pw", strings.ToLower(created.SecretKey)); err != nil {
		t.Fatal(err)
	}
	gotKey, _ := b.accountKey(hub)
	if !gotKey.Equal(wantKey) {
		t.Fatal("restored file derives a different account key")
	}
	aDev, _ := a.devicePub(context.Background(), hub)
	bDev, _ := b.devicePub(context.Background(), hub)
	if aDev == nil || aDev.Equal(bDev) {
		t.Fatal("each device needs its own device secret")
	}

	// From the phrase: same keys only with the same passphrase.
	c := newTestManager(t, t.TempDir())
	if _, err := c.RestorePhrase(created.Phrase, CreateOptions{Profile: ada, Password: "another long password", Passphrase: "extra"}); err != nil {
		t.Fatal(err)
	}
	if k, _ := c.accountKey(hub); !k.Equal(wantKey) {
		t.Fatal("phrase restore derives a different account key")
	}
	d := newTestManager(t, t.TempDir())
	if _, err := d.RestorePhrase(created.Phrase, CreateOptions{Profile: ada, Password: "another long password"}); err != nil {
		t.Fatal(err)
	}
	if k, _ := d.accountKey(hub); k.Equal(wantKey) {
		t.Fatal("a missing passphrase must give a different identity")
	}
	if _, err := newTestManager(t, t.TempDir()).RestorePhrase("abandon abandon", CreateOptions{Profile: ada, Password: "another long password"}); err == nil {
		t.Fatal("short phrase accepted")
	}
}

func TestParseInvite(t *testing.T) {
	cases := []struct{ in, hubAddr, hub, invite string }{
		{"https://hub.example/join#ABCD-1234", "", "https://hub.example", "ABCD-1234"},
		{"https://hub.example:8443/join?invite=XYZ", "", "https://hub.example:8443", "XYZ"},
		{"ourchive://join?hub=https%3A%2F%2Fhub.example&invite=Q1", "", "https://hub.example", "Q1"},
		{"  CODE-42 ", "hub.example", "hub.example", "CODE-42"},
	}
	for _, c := range cases {
		hub, invite, err := ParseInvite(c.in, c.hubAddr)
		if err != nil || hub != c.hub || invite != c.invite {
			t.Errorf("%q → %q %q %v", c.in, hub, invite, err)
		}
	}
	for _, bad := range []struct{ in, hub string }{{"", "x"}, {"CODE", ""}, {"https://hub.example/join", ""}} {
		if _, _, err := ParseInvite(bad.in, bad.hub); err == nil {
			t.Errorf("%q accepted", bad.in)
		}
	}
}
