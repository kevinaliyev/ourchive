package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ourchive/ourchive/internal/auth"
	"github.com/ourchive/ourchive/internal/hubidentity"
	"github.com/ourchive/ourchive/internal/identity"
)

// fakeIdentity plays the app: one identity on one hub, with any number of devices.
type fakeIdentity struct {
	t       *testing.T
	hubID   string
	acct    ed25519.PrivateKey
	devices map[string]ed25519.PrivateKey // name → device key
	listed  []string                      // device names in the current roster
	version uint64
}

func newFakeIdentity(t *testing.T, hubID string, seed byte) *fakeIdentity {
	t.Helper()
	var m identity.MasterSecret
	m[0] = seed
	acct, err := m.AccountKey(hubID, 0)
	if err != nil {
		t.Fatal(err)
	}
	return &fakeIdentity{t: t, hubID: hubID, acct: acct, devices: map[string]ed25519.PrivateKey{}}
}

func (f *fakeIdentity) device(name string) ed25519.PrivateKey {
	if k, ok := f.devices[name]; ok {
		return k
	}
	var d identity.DeviceSecret
	copy(d[:], name)
	d[31] = 0x5a
	k, err := d.DeviceKey(f.hubID)
	if err != nil {
		f.t.Fatal(err)
	}
	f.devices[name] = k
	return k
}

func pubOf(k ed25519.PrivateKey) ed25519.PublicKey { return k.Public().(ed25519.PublicKey) }

func (f *fakeIdentity) cert(name string, kind identity.DeviceKind) identity.Signed {
	s, err := identity.IssueCert(f.acct, f.hubID, pubOf(f.device(name)), kind, name, time.Now())
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

// roster signs a new device list (the next version) naming the given devices.
func (f *fakeIdentity) roster(names ...string) identity.Signed {
	f.version++
	f.listed = names
	return f.rosterAt(f.version, names...)
}

func (f *fakeIdentity) rosterAt(version uint64, names ...string) identity.Signed {
	devs := []identity.RosterDevice{}
	for _, n := range names {
		devs = append(devs, identity.RosterDevice{Pubkey: pubOf(f.device(n)), Kind: identity.KindDevice, Name: n})
	}
	s, err := identity.SignRoster(f.acct, identity.Roster{HubID: f.hubID, Version: version, Devices: devs, IssuedAt: time.Now()})
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

func (f *fakeIdentity) bundle(name string) hubidentity.KeyBundle {
	return hubidentity.KeyBundle{Cert: f.cert(name, identity.KindDevice), Roster: f.roster(name)}
}

func (f *fakeIdentity) joinRequest(invite, email, display, device string) hubidentity.JoinRequest {
	return hubidentity.JoinRequest{
		KeyBundle:   f.bundle(device),
		Invite:      invite,
		Email:       email,
		DisplayName: display,
		Sig:         identity.SignAction(f.acct, identity.ActionJoin, f.hubID, invite, email, display),
	}
}

type testHub struct {
	t     *testing.T
	app   *hubApp
	h     http.Handler
	hubID string
	admin *auth.User
	adm   *http.Cookie
}

func newIdentityTestHub(t *testing.T) *testHub {
	t.Helper()
	app, h := setupTestHub(t)
	admin, err := app.authSvc.SetupHostAdmin(context.Background(), "admin@example.com", "", "Admin", "password1234")
	if err != nil {
		t.Fatal(err)
	}
	return &testHub{t: t, app: app, h: h, hubID: app.identitySvc.HubID(), admin: admin, adm: makeSessionCookie(t, app.authSvc, admin.ID)}
}

func (th *testHub) invite(maxUses int) string {
	th.t.Helper()
	key, err := th.app.authSvc.CreateInviteKey(context.Background(), th.admin, auth.CreateInviteRequest{Role: auth.RoleMember, MaxUses: maxUses}, false)
	if err != nil {
		th.t.Fatal(err)
	}
	return key.Code
}

func sessionCookie(t *testing.T, rec interface{ Result() *http.Response }) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.SessionCookieName && c.Value != "" {
			return c
		}
	}
	t.Fatal("no session cookie set")
	return nil
}

// signedInAs returns the user ID the cookie is signed in as, or "".
func (th *testHub) signedInAs(c *http.Cookie) string {
	rec := doReq(th.t, th.h, http.MethodGet, "/api/auth/status", c, nil)
	var res struct {
		User *auth.User `json:"user"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if res.User == nil {
		return ""
	}
	return res.User.ID
}

func (th *testHub) join(f *fakeIdentity, invite, email, device string) (*http.Cookie, string) {
	th.t.Helper()
	rec := doReq(th.t, th.h, http.MethodPost, "/api/identity/join", nil, f.joinRequest(invite, email, "Ada", device))
	if rec.Code != http.StatusCreated {
		th.t.Fatalf("join: %d %s", rec.Code, rec.Body.String())
	}
	var res struct {
		User auth.User `json:"user"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	return sessionCookie(th.t, rec), res.User.ID
}

func (th *testHub) challenge() string {
	th.t.Helper()
	rec := doReq(th.t, th.h, http.MethodPost, "/api/identity/challenge", nil, nil)
	if rec.Code != http.StatusOK {
		th.t.Fatalf("challenge: %d %s", rec.Code, rec.Body.String())
	}
	var res struct {
		Nonce string `json:"nonce"`
		HubID string `json:"hub_id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if res.HubID != th.hubID {
		th.t.Fatalf("challenge hub_id = %q", res.HubID)
	}
	return res.Nonce
}

func signInRequest(f *fakeIdentity, device string, kind identity.DeviceKind, nonce string, ts time.Time) hubidentity.SignInRequest {
	sec := ts.Unix()
	return hubidentity.SignInRequest{
		Cert:      f.cert(device, kind),
		Nonce:     nonce,
		Timestamp: sec,
		Sig:       identity.SignAction(f.device(device), identity.ActionSignIn, f.hubID, nonce, strconv.FormatInt(sec, 10)),
	}
}

func (th *testHub) signIn(f *fakeIdentity, device string) (int, *http.Cookie) {
	th.t.Helper()
	rec := doReq(th.t, th.h, http.MethodPost, "/api/identity/session", nil, signInRequest(f, device, identity.KindDevice, th.challenge(), time.Now()))
	if rec.Code != http.StatusOK {
		return rec.Code, nil
	}
	return rec.Code, sessionCookie(th.t, rec)
}

func (th *testHub) putRoster(r identity.Signed) int {
	return doReq(th.t, th.h, http.MethodPut, "/api/identity/roster", nil, map[string]any{"roster": r}).Code
}

func TestIdentityHealthPinsHub(t *testing.T) {
	th := newIdentityTestHub(t)
	rec := doReq(t, th.h, http.MethodGet, "/api/health", nil, nil)
	var res struct {
		HubID      string `json:"hub_id"`
		HubPubkey  string `json:"hub_pubkey"`
		APIVersion int    `json:"api_version"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	pub, err := base64.StdEncoding.DecodeString(res.HubPubkey)
	if err != nil || !identity.CheckHubID(res.HubID, pub) {
		t.Fatalf("health hub_id %q doesn't match hub_pubkey %q", res.HubID, res.HubPubkey)
	}
	if res.APIVersion != clientAPIVersion {
		t.Fatalf("api_version = %d", res.APIVersion)
	}
}

func TestIdentityJoin(t *testing.T) {
	th := newIdentityTestHub(t)
	f := newFakeIdentity(t, th.hubID, 1)
	code := th.invite(1)

	// A bad signature is refused and doesn't use up the invite.
	bad := f.joinRequest(code, "ada@example.com", "Ada", "laptop")
	bad.Sig = identity.SignAction(f.acct, identity.ActionJoin, f.hubID, code, "eve@example.com", "Ada")
	if rec := doReq(t, th.h, http.MethodPost, "/api/identity/join", nil, bad); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad signature: %d %s", rec.Code, rec.Body.String())
	}
	// A certificate for another hub is refused.
	other := newFakeIdentity(t, "bbbbbbbbbbbbbbbbbbbbbbbbbb", 1)
	if rec := doReq(t, th.h, http.MethodPost, "/api/identity/join", nil, other.joinRequest(code, "ada@example.com", "Ada", "laptop")); rec.Code != http.StatusBadRequest {
		t.Fatalf("other hub: %d %s", rec.Code, rec.Body.String())
	}

	cookie, userID := th.join(f, code, "Ada@Example.com", "laptop")
	if th.signedInAs(cookie) != userID {
		t.Fatal("join should sign in")
	}
	u, _ := th.app.authSvc.GetUserByID(context.Background(), userID)
	if u.Email != "ada@example.com" || u.Role != auth.RoleMember || u.Username != "" {
		t.Fatalf("joined user = %+v", u)
	}
	// The account has no hub password.
	if _, err := th.app.authSvc.Authenticate(context.Background(), "ada@example.com", ""); err == nil {
		t.Fatal("empty password accepted")
	}

	// The single-use invite is spent.
	f2 := newFakeIdentity(t, th.hubID, 2)
	if rec := doReq(t, th.h, http.MethodPost, "/api/identity/join", nil, f2.joinRequest(code, "bob@example.com", "Bob", "pc")); rec.Code != http.StatusForbidden {
		t.Fatalf("spent invite: %d %s", rec.Code, rec.Body.String())
	}
	// The same email can't join twice.
	if rec := doReq(t, th.h, http.MethodPost, "/api/identity/join", nil, f2.joinRequest(th.invite(1), "ada@example.com", "Bob", "pc")); rec.Code != http.StatusConflict {
		t.Fatalf("same email: %d %s", rec.Code, rec.Body.String())
	}
	// The same account key can't join twice.
	f.version = 0
	if rec := doReq(t, th.h, http.MethodPost, "/api/identity/join", nil, f.joinRequest(th.invite(1), "ada2@example.com", "Ada", "laptop")); rec.Code != http.StatusConflict {
		t.Fatalf("same key: %d %s", rec.Code, rec.Body.String())
	}
}

func TestIdentityJoinAvatar(t *testing.T) {
	th := newIdentityTestHub(t)
	f := newFakeIdentity(t, th.hubID, 1)
	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 32)...)

	req := f.joinRequest(th.invite(1), "ada@example.com", "Ada", "laptop")
	req.Avatar = []byte("<svg onload=alert(1)>")
	if rec := doReq(t, th.h, http.MethodPost, "/api/identity/join", nil, req); rec.Code != http.StatusBadRequest {
		t.Fatalf("svg avatar: %d %s", rec.Code, rec.Body.String())
	}
	req.Avatar = png
	rec := doReq(t, th.h, http.MethodPost, "/api/identity/join", nil, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("join: %d %s", rec.Code, rec.Body.String())
	}
	var res struct {
		User auth.User `json:"user"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	got := doReq(t, th.h, http.MethodGet, "/api/users/"+res.User.ID+"/avatar", th.adm, nil)
	if got.Code != http.StatusOK || got.Header().Get("Content-Type") != "image/png" || got.Body.Len() != len(png) {
		t.Fatalf("avatar: %d %q %d bytes", got.Code, got.Header().Get("Content-Type"), got.Body.Len())
	}
}

func TestIdentitySignIn(t *testing.T) {
	th := newIdentityTestHub(t)
	f := newFakeIdentity(t, th.hubID, 1)
	_, userID := th.join(f, th.invite(1), "ada@example.com", "laptop")

	status, cookie := th.signIn(f, "laptop")
	if status != http.StatusOK || th.signedInAs(cookie) != userID {
		t.Fatalf("sign in: %d", status)
	}

	// Replay: the same nonce works only once.
	nonce := th.challenge()
	req := signInRequest(f, "laptop", identity.KindDevice, nonce, time.Now())
	if rec := doReq(t, th.h, http.MethodPost, "/api/identity/session", nil, req); rec.Code != http.StatusOK {
		t.Fatalf("first use: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doReq(t, th.h, http.MethodPost, "/api/identity/session", nil, req); rec.Code != http.StatusUnauthorized {
		t.Fatalf("replayed nonce: %d %s", rec.Code, rec.Body.String())
	}
	// A nonce the hub never issued.
	if rec := doReq(t, th.h, http.MethodPost, "/api/identity/session", nil, signInRequest(f, "laptop", identity.KindDevice, "made-up", time.Now())); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unknown nonce: %d", rec.Code)
	}
	// An expired nonce.
	nonce = th.challenge()
	th.app.identitySvc.Now = func() time.Time { return time.Now().Add(hubidentity.ChallengeTTL + time.Second) }
	rec := doReq(t, th.h, http.MethodPost, "/api/identity/session", nil, signInRequest(f, "laptop", identity.KindDevice, nonce, time.Now().Add(hubidentity.ChallengeTTL+time.Second)))
	th.app.identitySvc.Now = time.Now
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expired nonce: %d %s", rec.Code, rec.Body.String())
	}
	// A timestamp outside the 2-minute window.
	if rec := doReq(t, th.h, http.MethodPost, "/api/identity/session", nil, signInRequest(f, "laptop", identity.KindDevice, th.challenge(), time.Now().Add(-3*time.Minute))); rec.Code != http.StatusUnauthorized {
		t.Fatalf("old timestamp: %d %s", rec.Code, rec.Body.String())
	}
	// A signature by a different device key than the certificate names.
	nonce = th.challenge()
	req = signInRequest(f, "laptop", identity.KindDevice, nonce, time.Now())
	req.Sig = identity.SignAction(f.device("phone"), identity.ActionSignIn, f.hubID, nonce, strconv.FormatInt(req.Timestamp, 10))
	if rec := doReq(t, th.h, http.MethodPost, "/api/identity/session", nil, req); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong device signature: %d %s", rec.Code, rec.Body.String())
	}
	// A device with a valid certificate that isn't in the device list.
	if status, _ := th.signIn(f, "phone"); status != http.StatusForbidden {
		t.Fatalf("unlisted device: %d", status)
	}
	// Server keys can't open sessions.
	if rec := doReq(t, th.h, http.MethodPost, "/api/identity/session", nil, signInRequest(f, "laptop", identity.KindServer, th.challenge(), time.Now())); rec.Code != http.StatusForbidden {
		t.Fatalf("server key: %d %s", rec.Code, rec.Body.String())
	}
	// An account key the hub doesn't know.
	stranger := newFakeIdentity(t, th.hubID, 9)
	if rec := doReq(t, th.h, http.MethodPost, "/api/identity/session", nil, signInRequest(stranger, "laptop2", identity.KindDevice, th.challenge(), time.Now())); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unknown key: %d %s", rec.Code, rec.Body.String())
	}
}

func TestIdentityRoster(t *testing.T) {
	th := newIdentityTestHub(t)
	f := newFakeIdentity(t, th.hubID, 1)
	th.join(f, th.invite(1), "ada@example.com", "laptop") // roster v1: laptop

	if status, _ := th.signIn(f, "phone"); status != http.StatusForbidden {
		t.Fatalf("phone before listing: %d", status)
	}
	v2 := f.roster("laptop", "phone")
	if code := th.putRoster(v2); code != http.StatusOK {
		t.Fatalf("roster v2: %d", code)
	}
	_, phoneCookie := th.signIn(f, "phone")
	if phoneCookie == nil {
		t.Fatal("phone should sign in once listed")
	}

	// Stale and replayed lists are refused.
	if code := th.putRoster(v2); code != http.StatusConflict {
		t.Fatalf("replayed v2: %d", code)
	}
	if code := th.putRoster(f.rosterAt(1, "laptop", "phone", "tablet")); code != http.StatusConflict {
		t.Fatalf("stale v1: %d", code)
	}
	// A list signed by a key the hub doesn't know.
	if code := th.putRoster(newFakeIdentity(t, th.hubID, 7).roster("x")); code != http.StatusUnauthorized {
		t.Fatalf("unknown key roster: %d", code)
	}

	// Dropping the phone ends its session and refuses it from then on.
	if code := th.putRoster(f.roster("laptop")); code != http.StatusOK {
		t.Fatalf("roster v3: %d", code)
	}
	if th.signedInAs(phoneCookie) != "" {
		t.Fatal("dropped device's session should end")
	}
	if status, _ := th.signIn(f, "phone"); status != http.StatusForbidden {
		t.Fatalf("dropped phone: %d", status)
	}
	if status, _ := th.signIn(f, "laptop"); status != http.StatusOK {
		t.Fatalf("laptop still listed: %d", status)
	}
}

func TestIdentityRevokeDeviceAndKey(t *testing.T) {
	th := newIdentityTestHub(t)
	f := newFakeIdentity(t, th.hubID, 1)
	_, userID := th.join(f, th.invite(1), "ada@example.com", "laptop")
	th.putRoster(f.roster("laptop", "phone"))
	_, phoneCookie := th.signIn(f, "phone")
	_, laptopCookie := th.signIn(f, "laptop")

	info := th.identityInfo(userID)
	if len(info.Keys) != 1 || len(info.Devices) != 2 || info.RosterVersion != 2 {
		t.Fatalf("identity info = %+v", info)
	}
	var phoneID string
	for _, d := range info.Devices {
		if d.Name == "phone" {
			phoneID = d.ID
		}
		if !d.InRoster || d.Fingerprint == "" {
			t.Fatalf("device = %+v", d)
		}
	}

	// Members can't use admin actions.
	if rec := doReq(t, th.h, http.MethodPost, "/api/users/"+userID+"/identity/devices/"+phoneID+"/revoke", laptopCookie, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("member revoke: %d", rec.Code)
	}
	if rec := doReq(t, th.h, http.MethodPost, "/api/users/"+userID+"/identity/devices/"+phoneID+"/revoke", th.adm, nil); rec.Code != http.StatusOK {
		t.Fatalf("revoke device: %d %s", rec.Code, rec.Body.String())
	}
	if th.signedInAs(phoneCookie) != "" {
		t.Fatal("revoked device's session should end")
	}
	// Still listed in the roster, but revoked is sticky.
	if status, _ := th.signIn(f, "phone"); status != http.StatusForbidden {
		t.Fatalf("revoked device: %d", status)
	}
	if th.signedInAs(laptopCookie) != userID {
		t.Fatal("other device should stay signed in")
	}

	// Revoking the account key ends every app session and refuses sign-in.
	keyID := info.Keys[0].ID
	if rec := doReq(t, th.h, http.MethodPost, "/api/users/"+userID+"/identity/keys/"+keyID+"/revoke", th.adm, nil); rec.Code != http.StatusOK {
		t.Fatalf("revoke key: %d %s", rec.Code, rec.Body.String())
	}
	if th.signedInAs(laptopCookie) != "" {
		t.Fatal("revoked key's sessions should end")
	}
	if status, _ := th.signIn(f, "laptop"); status != http.StatusUnauthorized {
		t.Fatalf("revoked key: %d", status)
	}
	if code := th.putRoster(f.roster("laptop")); code != http.StatusUnauthorized {
		t.Fatalf("roster from revoked key: %d", code)
	}
}

func (th *testHub) identityInfo(userID string) hubidentity.UserIdentity {
	th.t.Helper()
	rec := doReq(th.t, th.h, http.MethodGet, "/api/users/"+userID+"/identity", th.adm, nil)
	if rec.Code != http.StatusOK {
		th.t.Fatalf("identity info: %d %s", rec.Code, rec.Body.String())
	}
	var info hubidentity.UserIdentity
	_ = json.Unmarshal(rec.Body.Bytes(), &info)
	return info
}

func TestIdentityLink(t *testing.T) {
	th := newIdentityTestHub(t)
	ctx := context.Background()
	u, err := th.app.authSvc.CreateUserWithOptions(ctx, auth.CreateUserOptions{Email: "web@example.com", DisplayName: "Web", Password: "password1234", IdentityMode: "email_only"})
	if err != nil {
		t.Fatal(err)
	}
	other, _ := th.app.authSvc.CreateUserWithOptions(ctx, auth.CreateUserOptions{Email: "other@example.com", DisplayName: "Other", Password: "password1234", IdentityMode: "email_only"})
	webCookie := makeSessionCookie(t, th.app.authSvc, u.ID)
	f := newFakeIdentity(t, th.hubID, 3)

	link := func(c *http.Cookie, signFor string) int {
		req := hubidentity.LinkRequest{KeyBundle: f.bundle("laptop"), Sig: identity.SignAction(f.acct, identity.ActionLink, th.hubID, signFor)}
		return doReq(t, th.h, http.MethodPost, "/api/identity/link", c, req).Code
	}
	if code := link(nil, u.ID); code != http.StatusUnauthorized {
		t.Fatalf("link without session: %d", code)
	}
	// A signature made for another account can't link this one.
	if code := link(webCookie, other.ID); code != http.StatusUnauthorized {
		t.Fatalf("link signed for another user: %d", code)
	}
	if code := link(webCookie, u.ID); code != http.StatusOK {
		t.Fatalf("link: %d", code)
	}
	if code := link(webCookie, u.ID); code != http.StatusConflict {
		t.Fatalf("second link: %d", code)
	}
	if status, c := th.signIn(f, "laptop"); status != http.StatusOK || th.signedInAs(c) != u.ID {
		t.Fatalf("sign in after link: %d", status)
	}
	// The web password still works.
	if _, err := th.app.authSvc.Authenticate(ctx, "web@example.com", "password1234"); err != nil {
		t.Fatal("password sign-in should keep working after linking")
	}
}

func TestIdentityMove(t *testing.T) {
	th := newIdentityTestHub(t)
	oldID := newFakeIdentity(t, th.hubID, 1)
	webCookie, userID := th.join(oldID, th.invite(1), "ada@example.com", "laptop")
	pwCookie := makeSessionCookie(t, th.app.authSvc, userID) // a non-app session

	newID := newFakeIdentity(t, th.hubID, 2)
	stmt, err := identity.SignMove(oldID.acct, th.hubID, pubOf(newID.acct), time.Now())
	if err != nil {
		t.Fatal(err)
	}

	// The bundle must come from the new key named in the statement.
	third := newFakeIdentity(t, th.hubID, 3)
	if rec := doReq(t, th.h, http.MethodPost, "/api/identity/move", nil, hubidentity.MoveRequest{KeyBundle: third.bundle("laptop"), Statement: stmt}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bundle from another key: %d %s", rec.Code, rec.Body.String())
	}

	rec := doReq(t, th.h, http.MethodPost, "/api/identity/move", nil, hubidentity.MoveRequest{KeyBundle: newID.bundle("laptop"), Statement: stmt})
	if rec.Code != http.StatusOK {
		t.Fatalf("move: %d %s", rec.Code, rec.Body.String())
	}
	if th.signedInAs(sessionCookie(t, rec)) != userID {
		t.Fatal("move keeps the same account")
	}
	if th.signedInAs(webCookie) != "" {
		t.Fatal("old app sessions should end")
	}
	if th.signedInAs(pwCookie) != userID {
		t.Fatal("non-app sessions are kept")
	}
	if status, _ := th.signIn(oldID, "laptop"); status != http.StatusUnauthorized {
		t.Fatalf("old key after move: %d", status)
	}
	if status, _ := th.signIn(newID, "laptop"); status != http.StatusOK {
		t.Fatalf("new key after move: %d", status)
	}
	// Replaying the statement fails: the old key is no longer active.
	newID2 := newFakeIdentity(t, th.hubID, 4)
	if rec := doReq(t, th.h, http.MethodPost, "/api/identity/move", nil, hubidentity.MoveRequest{KeyBundle: newID2.bundle("pc"), Statement: stmt}); rec.Code != http.StatusBadRequest && rec.Code != http.StatusUnauthorized {
		t.Fatalf("replayed move: %d %s", rec.Code, rec.Body.String())
	}
	info := th.identityInfo(userID)
	if len(info.Keys) != 2 || info.Keys[0].RevokedAt == "" || info.Keys[0].ReplacedBy != info.Keys[1].ID {
		t.Fatalf("keys after move = %+v", info.Keys)
	}
}

func TestIdentityRelink(t *testing.T) {
	th := newIdentityTestHub(t)
	lost := newFakeIdentity(t, th.hubID, 1)
	_, userID := th.join(lost, th.invite(1), "ada@example.com", "laptop")

	rec := doReq(t, th.h, http.MethodPost, "/api/users/"+userID+"/identity/relink-code", th.adm, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("relink code: %d %s", rec.Code, rec.Body.String())
	}
	var res struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &res)

	fresh := newFakeIdentity(t, th.hubID, 2)
	relink := func(f *fakeIdentity, code string) int {
		req := hubidentity.RelinkRequest{KeyBundle: f.bundle("pc"), Code: code, Sig: identity.SignAction(f.acct, identity.ActionRelink, th.hubID, code)}
		return doReq(t, th.h, http.MethodPost, "/api/identity/relink", nil, req).Code
	}
	if code := relink(fresh, "WRONG-CODE"); code != http.StatusForbidden {
		t.Fatalf("wrong code: %d", code)
	}
	// Typed in lower case without dashes still works.
	typed := strings.ToLower(strings.ReplaceAll(res.Code, "-", ""))
	if code := relink(fresh, typed); code != http.StatusOK {
		t.Fatalf("relink: %d", code)
	}
	if code := relink(newFakeIdentity(t, th.hubID, 3), res.Code); code != http.StatusForbidden {
		t.Fatalf("reused code: %d", code)
	}
	if status, _ := th.signIn(lost, "laptop"); status != http.StatusUnauthorized {
		t.Fatalf("lost key after relink: %d", status)
	}
	if status, c := th.signIn(fresh, "pc"); status != http.StatusOK || th.signedInAs(c) != userID {
		t.Fatalf("new key after relink: %d", status)
	}
}

func TestAdminLabelIsAdminOnly(t *testing.T) {
	th := newIdentityTestHub(t)
	f := newFakeIdentity(t, th.hubID, 1)
	memberCookie, userID := th.join(f, th.invite(1), "ada@example.com", "laptop")

	if rec := doReq(t, th.h, http.MethodPatch, "/api/users/"+userID+"/label", memberCookie, map[string]string{"label": "x"}); rec.Code != http.StatusForbidden {
		t.Fatalf("member sets label: %d", rec.Code)
	}
	if rec := doReq(t, th.h, http.MethodPatch, "/api/users/"+userID+"/label", th.adm, map[string]string{"label": "Ada from book club"}); rec.Code != http.StatusOK {
		t.Fatalf("admin sets label: %d %s", rec.Code, rec.Body.String())
	}
	users := doReq(t, th.h, http.MethodGet, "/api/users", th.adm, nil).Body.String()
	if !strings.Contains(users, "Ada from book club") {
		t.Fatalf("admin user list lacks the label: %s", users)
	}
	for _, path := range []string{"/api/auth/status", "/api/users"} {
		if body := doReq(t, th.h, http.MethodGet, path, memberCookie, nil).Body.String(); strings.Contains(body, "book club") {
			t.Fatalf("%s leaks the label to the member: %s", path, body)
		}
	}
}

func TestUsernameLoginNotice(t *testing.T) {
	th := newIdentityTestHub(t)
	ctx := context.Background()
	if _, err := th.app.authSvc.CreateUserWithOptions(ctx, auth.CreateUserOptions{Email: "u@example.com", Username: "legacy", DisplayName: "L", Password: "password1234", IdentityMode: "both"}); err != nil {
		t.Fatal(err)
	}
	byName := doReq(t, th.h, http.MethodPost, "/api/auth/login", nil, map[string]string{"identifier": "legacy", "password": "password1234"})
	byEmail := doReq(t, th.h, http.MethodPost, "/api/auth/login", nil, map[string]string{"identifier": "u@example.com", "password": "password1234"})
	if byName.Code != http.StatusOK || !strings.Contains(byName.Body.String(), `"notice"`) {
		t.Fatalf("username login: %d %s", byName.Code, byName.Body.String())
	}
	if byEmail.Code != http.StatusOK || strings.Contains(byEmail.Body.String(), `"notice"`) {
		t.Fatalf("email login: %d %s", byEmail.Code, byEmail.Body.String())
	}
}
