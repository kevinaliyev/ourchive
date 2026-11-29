package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net/http/httptest"
	"testing"

	"github.com/ourchive/ourchive/internal/auth"
	"github.com/ourchive/ourchive/internal/clientidentity"
	"github.com/ourchive/ourchive/internal/identity"
)

// TestRemoveDeviceFromAllHubs: a server on two hubs (a different key on each) is found by name on
// both and removed from both; this app install is never matched.
func TestRemoveDeviceFromAllHubs(t *testing.T) {
	ctx := context.Background()
	m, err := clientidentity.New(clientidentity.Options{Dir: t.TempDir(), DeviceName: "laptop", KDF: &identity.KDFParams{Memory: 64, Time: 1, Threads: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Create(clientidentity.CreateOptions{Profile: identity.Profile{DisplayName: "Ada", Email: "ada@example.com"}, Password: "correct horse battery staple"}); err != nil {
		t.Fatal(err)
	}
	var hubIDs []string
	for i := 0; i < 2; i++ {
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
		sess, err := m.Join(ctx, clientidentity.JoinOptions{HubURL: srv.URL, Invite: inv.Code})
		if err != nil {
			t.Fatalf("Join: %v", err)
		}
		pub, _, _ := ed25519.GenerateKey(rand.Reader)
		if _, err := m.CertifyHost(ctx, sess.HubID, pub, "nas"); err != nil {
			t.Fatal(err)
		}
		hubIDs = append(hubIDs, sess.HubID)
	}
	if self, _ := m.FindDeviceEverywhere(ctx, "laptop", "device"); len(self) != 0 {
		t.Fatalf("this app install matched: %+v", self)
	}
	matches, failed := m.FindDeviceEverywhere(ctx, "nas", "server")
	if len(matches) != 2 || len(failed) != 0 {
		t.Fatalf("matches %+v, failed %v", matches, failed)
	}
	if f := m.RemoveDevices(ctx, matches); len(f) != 0 {
		t.Fatalf("RemoveDevices: %v", f)
	}
	for _, id := range hubIDs {
		devs, err := m.Devices(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if len(devs) != 1 || !devs[0].This {
			t.Fatalf("hub %s still lists %+v", id, devs)
		}
	}
}
