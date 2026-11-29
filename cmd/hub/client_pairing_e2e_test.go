package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ourchive/ourchive/internal/auth"
	"github.com/ourchive/ourchive/internal/clientidentity"
	"github.com/ourchive/ourchive/internal/hubidentity"
	"github.com/ourchive/ourchive/internal/identity"
)

// TestAppPairsAServer runs "Add a server" against a real hub over HTTP: the app's identity joins,
// a server starts pairing, the app approves the code, and the server collects its certificate.
func TestAppPairsAServer(t *testing.T) {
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

	m, err := clientidentity.New(clientidentity.Options{Dir: t.TempDir(), DeviceName: "laptop", KDF: &identity.KDFParams{Memory: 64, Time: 1, Threads: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Create(clientidentity.CreateOptions{Profile: identity.Profile{DisplayName: "Ada", Email: "ada@example.com"}, Password: "correct horse battery staple"}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	sess, err := m.Join(ctx, clientidentity.JoinOptions{HubURL: srv.URL, Invite: inv.Code})
	if err != nil {
		t.Fatalf("Join: %v", err)
	}

	// The server starts pairing with its own device key for this hub.
	var secret identity.DeviceSecret
	secret[0] = 0x7
	serverKey, _ := secret.DeviceKey(sess.HubID)
	body, _ := json.Marshal(hubidentity.PairingStart{DevicePubkey: pubOf(serverKey), Name: "nas"})
	resp, err := http.Post(srv.URL+"/api/identity/pairing", "application/json", bytes.NewReader(body))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("start pairing: %v %v", resp, err)
	}
	var started struct {
		Code string `json:"code"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&started)
	resp.Body.Close()

	// The app looks the code up, then approves it.
	p, err := m.LookupServer(ctx, sess.HubID, started.Code, sess.Token)
	if err != nil || p.Name != "nas" || !p.DevicePubkey.Equal(pubOf(serverKey)) {
		t.Fatalf("LookupServer: %+v, %v", p, err)
	}
	if _, err := m.PairServer(ctx, sess.HubID, started.Code, sess.Token); err != nil {
		t.Fatalf("PairServer: %v", err)
	}

	// The server collects a server certificate signed by the identity's account key.
	code := strings.ReplaceAll(started.Code, "-", "")
	ts := time.Now().Unix()
	body, _ = json.Marshal(hubidentity.PairingCollect{Unix: ts, Sig: identity.SignAction(serverKey, identity.ActionPairCollect, sess.HubID, code, strconv.FormatInt(ts, 10))})
	resp, err = http.Post(srv.URL+"/api/identity/pairing/"+started.Code+"/collect", "application/json", bytes.NewReader(body))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("collect: %v %v", resp, err)
	}
	var collected struct {
		Cert identity.Signed `json:"cert"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&collected)
	resp.Body.Close()
	cert, err := identity.VerifyCert(collected.Cert, sess.HubID)
	if err != nil || cert.Kind != identity.KindServer || cert.Name != "nas" {
		t.Fatalf("collected cert: %+v, %v", cert, err)
	}

	// The app's laptop can still sign in: the new device list kept it.
	if _, err := m.SignIn(ctx, srv.URL); err != nil {
		t.Fatalf("SignIn after pairing: %v", err)
	}
}
