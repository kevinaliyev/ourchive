package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/ourchive/ourchive/internal/auth"
	"github.com/ourchive/ourchive/internal/clientidentity"
	"github.com/ourchive/ourchive/internal/hubidentity"
	"github.com/ourchive/ourchive/internal/identity"
)

// TestPhraseRestoreKeepsOtherDevices: restoring from the recovery phrase on a new device finds the
// account on a hub that's added back, and adds the new device to the hub's device list instead
// of replacing it, so the first device and a server stay. Both devices then show the same list.
func TestPhraseRestoreKeepsOtherDevices(t *testing.T) {
	ctx := context.Background()
	app, h := setupTestHub(t)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	admin, err := app.authSvc.SetupHostAdmin(ctx, "admin@example.com", "", "Admin", "password1234")
	if err != nil {
		t.Fatal(err)
	}
	inv, err := app.authSvc.CreateInviteKey(ctx, admin, auth.CreateInviteRequest{Role: auth.RoleMember, MaxUses: 1}, false)
	if err != nil {
		t.Fatal(err)
	}
	kdf := &identity.KDFParams{Memory: 64, Time: 1, Threads: 1}
	profile := identity.Profile{DisplayName: "Ada", Email: "ada@example.com"}
	const pw = "correct horse battery staple"

	laptop, err := clientidentity.New(clientidentity.Options{Dir: t.TempDir(), DeviceName: "laptop", KDF: kdf})
	if err != nil {
		t.Fatal(err)
	}
	created, err := laptop.Create(clientidentity.CreateOptions{Profile: profile, Password: pw})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := laptop.Join(ctx, clientidentity.JoinOptions{HubURL: srv.URL, Invite: inv.Code})
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	nasPub, _, _ := ed25519.GenerateKey(rand.Reader)
	if _, err := laptop.CertifyHost(ctx, sess.HubID, nasPub, "nas"); err != nil {
		t.Fatalf("CertifyHost: %v", err)
	}

	desktop, err := clientidentity.New(clientidentity.Options{Dir: t.TempDir(), DeviceName: "desktop", KDF: kdf})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := desktop.RestorePhrase(created.Phrase, clientidentity.CreateOptions{Profile: profile, Password: pw}); err != nil {
		t.Fatalf("RestorePhrase: %v", err)
	}
	if _, err := desktop.SignIn(ctx, srv.URL); err == nil {
		t.Fatal("a restored identity signed in before the hub was added back")
	}
	ok, err := desktop.Recognize(ctx, srv.URL)
	if err != nil || !ok {
		t.Fatalf("Recognize = %v, %v", ok, err)
	}
	if _, err := desktop.SignIn(ctx, srv.URL); err != nil {
		t.Fatalf("restored device sign-in: %v", err)
	}

	names := func(m *clientidentity.Manager) map[string]bool {
		t.Helper()
		devs, err := m.Devices(ctx, sess.HubID)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, d := range devs {
			out[d.Name] = true
		}
		return out
	}
	for who, m := range map[string]*clientidentity.Manager{"desktop": desktop, "laptop": laptop} {
		if got := names(m); len(got) != 3 || !got["laptop"] || !got["desktop"] || !got["nas"] {
			t.Fatalf("%s sees devices %v, want laptop, desktop and nas", who, got)
		}
	}
	if _, err := laptop.SignIn(ctx, srv.URL); err != nil {
		t.Fatalf("the first device was shut out by the restore: %v", err)
	}

	// A different identity isn't recognized.
	stranger, err := clientidentity.New(clientidentity.Options{Dir: t.TempDir(), DeviceName: "x", KDF: kdf})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stranger.Create(clientidentity.CreateOptions{Profile: identity.Profile{DisplayName: "Eve", Email: "eve@example.com"}, Password: pw}); err != nil {
		t.Fatal(err)
	}
	if ok, err := stranger.Recognize(ctx, srv.URL); ok || err != nil {
		t.Fatalf("a stranger was recognized: %v, %v", ok, err)
	}
}

func TestLatestRosterNeedsTheAccountKey(t *testing.T) {
	ctx := context.Background()
	app, _ := setupTestHub(t)
	svc := app.identitySvc
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	now := svc.Now().Unix()
	sign := func(k ed25519.PrivateKey, ts int64) []byte {
		return identity.SignAction(k, identity.ActionRosterGet, svc.HubID(), strconvI(ts))
	}
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	for name, req := range map[string]hubidentityRosterReq{
		"wrong key":     {pub, now, sign(other, now)},
		"old timestamp": {pub, now - 3600, sign(priv, now-3600)},
		"unknown key":   {pub, now, sign(priv, now)},
	} {
		if _, err := svc.LatestRoster(ctx, req.toReq()); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

type hubidentityRosterReq struct {
	pub ed25519.PublicKey
	ts  int64
	sig []byte
}

func (r hubidentityRosterReq) toReq() hubidentity.RosterRequest {
	return hubidentity.RosterRequest{AccountPubkey: r.pub, Timestamp: r.ts, Sig: r.sig}
}

func strconvI(v int64) string { return strconv.FormatInt(v, 10) }
