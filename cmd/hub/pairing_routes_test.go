package main

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/ourchive/ourchive/internal/hubidentity"
	"github.com/ourchive/ourchive/internal/identity"
)

// TestServerPairing walks "Add a server": the server starts pairing, the owner looks the code up
// and approves it with a server certificate and device list, and the server collects the cert.
func TestServerPairing(t *testing.T) {
	th := newIdentityTestHub(t)
	f := newFakeIdentity(t, th.hubID, 1)
	owner, ownerID := th.join(f, th.invite(1), "ada@example.com", "laptop")
	other, _ := th.join(newFakeIdentity(t, th.hubID, 2), th.invite(1), "bob@example.com", "phone")

	var secret identity.DeviceSecret
	secret[0] = 0x42
	serverKey, err := secret.DeviceKey(th.hubID)
	if err != nil {
		t.Fatal(err)
	}
	serverPub := pubOf(serverKey)

	// 1. The server starts pairing.
	rec := doReq(t, th.h, http.MethodPost, "/api/identity/pairing", nil, hubidentity.PairingStart{DevicePubkey: serverPub, Name: "nas"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("start: %d %s", rec.Code, rec.Body.String())
	}
	var started struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &started)
	if started.Code == "" {
		t.Fatal("no code")
	}
	collect := func(code string, key []byte) int {
		ts := time.Now().Unix()
		sig := identity.SignAction(key, identity.ActionPairCollect, th.hubID, code, strconv.FormatInt(ts, 10))
		return doReq(t, th.h, http.MethodPost, "/api/identity/pairing/"+code+"/collect", nil, hubidentity.PairingCollect{Unix: ts, Sig: sig}).Code
	}
	code := started.Code
	normalized := ""
	for _, r := range code {
		if r != '-' {
			normalized += string(r)
		}
	}

	// Before approval the server waits; a different key can't even ask.
	if got := collect(normalized, serverKey); got != http.StatusAccepted {
		t.Fatalf("collect before approval: %d, want 202", got)
	}
	var stranger identity.DeviceSecret
	stranger[0] = 0x99
	strangerKey, _ := stranger.DeviceKey(th.hubID)
	if got := collect(normalized, strangerKey); got != http.StatusUnauthorized {
		t.Fatalf("collect with another key: %d, want 401", got)
	}

	// 2. Lookup needs a session and shows the server.
	if rec := doReq(t, th.h, http.MethodGet, "/api/identity/pairing/"+code, nil, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("lookup without a session: %d", rec.Code)
	}
	rec = doReq(t, th.h, http.MethodGet, "/api/identity/pairing/"+code, owner, nil)
	var pending hubidentity.PendingPairing
	_ = json.Unmarshal(rec.Body.Bytes(), &pending)
	if rec.Code != http.StatusOK || pending.Name != "nas" || !pending.DevicePubkey.Equal(serverPub) {
		t.Fatalf("lookup: %d %+v", rec.Code, pending)
	}

	// 3. The owner approves with a server cert and a device list naming laptop + nas.
	cert, err := identity.IssueCert(f.acct, th.hubID, serverPub, identity.KindServer, "nas", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f.version++
	roster, err := identity.SignRoster(f.acct, identity.Roster{HubID: th.hubID, Version: f.version, IssuedAt: time.Now(), Devices: []identity.RosterDevice{
		{Pubkey: pubOf(f.device("laptop")), Kind: identity.KindDevice, Name: "laptop"},
		{Pubkey: serverPub, Kind: identity.KindServer, Name: "nas"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	body := hubidentity.PairingComplete{Cert: cert, Roster: roster}
	// Another member can't approve someone else's key.
	if rec := doReq(t, th.h, http.MethodPost, "/api/identity/pairing/"+code+"/complete", other, body); rec.Code != http.StatusForbidden {
		t.Fatalf("complete by another member: %d %s", rec.Code, rec.Body.String())
	}
	// A device certificate (not a server one) is refused.
	devCert, _ := identity.IssueCert(f.acct, th.hubID, serverPub, identity.KindDevice, "nas", time.Now())
	if rec := doReq(t, th.h, http.MethodPost, "/api/identity/pairing/"+code+"/complete", owner, hubidentity.PairingComplete{Cert: devCert, Roster: roster}); rec.Code != http.StatusBadRequest {
		t.Fatalf("complete with a device cert: %d", rec.Code)
	}
	if rec := doReq(t, th.h, http.MethodPost, "/api/identity/pairing/"+code+"/complete", owner, body); rec.Code != http.StatusOK {
		t.Fatalf("complete: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doReq(t, th.h, http.MethodPost, "/api/identity/pairing/"+code+"/complete", owner, body); rec.Code != http.StatusConflict {
		t.Fatalf("second complete: %d, want 409", rec.Code)
	}

	// 4. The server collects its certificate, and the hub now lists it as the owner's server.
	ts := time.Now().Unix()
	rec = doReq(t, th.h, http.MethodPost, "/api/identity/pairing/"+code+"/collect", nil, hubidentity.PairingCollect{
		Unix: ts, Sig: identity.SignAction(serverKey, identity.ActionPairCollect, th.hubID, normalized, strconv.FormatInt(ts, 10)),
	})
	var collected struct {
		Cert identity.Signed `json:"cert"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &collected)
	if rec.Code != http.StatusOK {
		t.Fatalf("collect: %d %s", rec.Code, rec.Body.String())
	}
	got, err := identity.VerifyCert(collected.Cert, th.hubID)
	if err != nil || got.Kind != identity.KindServer || !got.DevicePubkey.Equal(serverPub) {
		t.Fatalf("collected cert: %+v, %v", got, err)
	}
	info := th.identityInfo(ownerID)
	found := false
	for _, d := range info.Devices {
		if d.Kind == string(identity.KindServer) && d.Name == "nas" {
			found = true
		}
	}
	if !found {
		t.Fatalf("hub doesn't list the paired server: %+v", info.Devices)
	}

	// A server key can't be used to open a session (servers will use the tunnel instead).
	nonce := th.challenge()
	sec := time.Now().Unix()
	signIn := hubidentity.SignInRequest{Cert: cert, Nonce: nonce, Timestamp: sec,
		Sig: identity.SignAction(serverKey, identity.ActionSignIn, th.hubID, nonce, strconv.FormatInt(sec, 10))}
	if rec := doReq(t, th.h, http.MethodPost, "/api/identity/session", nil, signIn); rec.Code == http.StatusOK {
		t.Fatal("a server certificate must not open a session")
	}
}
