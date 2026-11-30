package main

// Website sign-in with the app (design §10): the app asks POST /api/auth/web-handoff for a
// one-time code over its key session, and the browser redeems it at GET /auth/app.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ourchive/ourchive/internal/auth"
	"github.com/ourchive/ourchive/internal/hubidentity"
)

// webHandoffCode asks for a code over cookie and returns it, or fails the test.
func (th *testHub) webHandoffCode(cookie *http.Cookie) string {
	th.t.Helper()
	rec := doReq(th.t, th.h, http.MethodPost, "/api/auth/web-handoff", cookie, map[string]any{})
	if rec.Code != http.StatusOK {
		th.t.Fatalf("web-handoff: %d %s", rec.Code, rec.Body.String())
	}
	var res struct {
		Code      string `json:"code"`
		ExpiresAt string `json:"expires_at"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if len(res.Code) < 43 || res.ExpiresAt == "" {
		th.t.Fatalf("web-handoff answer = %s", rec.Body.String())
	}
	return res.Code
}

// openInBrowser plays the browser following the app's link. site is its Sec-Fetch-Site header
// ("" for a browser that sends none). It returns the browser's new session cookie, or nil, and
// the sign-in error the redirect carries.
func (th *testHub) openInBrowser(code, site string, existing *http.Cookie) (*httptest.ResponseRecorder, *http.Cookie, string) {
	th.t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/auth/app?code="+url.QueryEscape(code), nil)
	if site != "" {
		req.Header.Set("Sec-Fetch-Site", site)
	}
	if existing != nil {
		req.AddCookie(existing)
	}
	rec := httptest.NewRecorder()
	th.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		th.t.Fatalf("/auth/app answered %d, want 303", rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		th.t.Fatalf("Cache-Control = %q", cc)
	}
	if rp := rec.Header().Get("Referrer-Policy"); rp != "no-referrer" {
		th.t.Fatalf("Referrer-Policy = %q", rp)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || loc.Path != "/" {
		th.t.Fatalf("redirect to %q", rec.Header().Get("Location"))
	}
	if strings.Contains(loc.RawQuery, "code=") {
		th.t.Fatalf("the code stays in the address bar: %q", loc.String())
	}
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.SessionCookieName && c.Value != "" {
			cookie = c
		}
	}
	return rec, cookie, loc.Query().Get("auth_error")
}

func (th *testHub) mustOpenInBrowser(code string) *http.Cookie {
	th.t.Helper()
	rec, cookie, authErr := th.openInBrowser(code, "none", nil)
	if cookie == nil || authErr != "" || rec.Header().Get("Location") != webHandoffLanding {
		th.t.Fatalf("browser not signed in: location %q, error %q", rec.Header().Get("Location"), authErr)
	}
	return cookie
}

func (th *testHub) refused(code, site, want string) {
	th.t.Helper()
	_, cookie, authErr := th.openInBrowser(code, site, nil)
	if cookie != nil {
		th.t.Fatal("a refused sign-in set a session cookie")
	}
	if !strings.Contains(authErr, want) {
		th.t.Fatalf("auth_error = %q, want it to mention %q", authErr, want)
	}
}

func TestWebHandoffSignsTheBrowserIn(t *testing.T) {
	th := newIdentityTestHub(t)
	f := newFakeIdentity(t, th.hubID, 1)
	appCookie, userID := th.join(f, th.invite(1), "ada@example.com", "laptop")

	if rec := doReq(t, th.h, http.MethodPost, "/api/auth/web-handoff", nil, map[string]any{}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous: %d", rec.Code)
	}

	// The browser lands signed in, with a session of its own.
	browser := th.mustOpenInBrowser(th.webHandoffCode(appCookie))
	if browser.Value == appCookie.Value || th.signedInAs(browser) != userID || !browser.HttpOnly {
		t.Fatalf("browser session = %+v", browser)
	}
	// A browser without fetch metadata works too; any session it had before is ended.
	old := makeSessionCookie(t, th.app.authSvc, th.admin.ID)
	_, second, authErr := th.openInBrowser(th.webHandoffCode(appCookie), "", old)
	if second == nil || authErr != "" || th.signedInAs(second) != userID {
		t.Fatalf("no fetch metadata: cookie %v, error %q", second, authErr)
	}
	if th.signedInAs(old) != "" {
		t.Fatal("the browser's earlier session should end")
	}
	if th.signedInAs(appCookie) != userID {
		t.Fatal("the app's own session should keep working")
	}

	// Replay: a code works once.
	code := th.webHandoffCode(appCookie)
	th.mustOpenInBrowser(code)
	th.refused(code, "none", "already used")
	th.refused("not-a-real-code", "none", "already used")
	th.refused("", "none", "invalid")

	// A browser signed in with a code can't ask for another one.
	rec := doReq(t, th.h, http.MethodPost, "/api/auth/web-handoff", browser, map[string]any{})
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), hubidentity.CodeIdentitySessionRequired) {
		t.Fatalf("code from a browser session: %d %s", rec.Code, rec.Body.String())
	}
}

func TestWebHandoffOnlyFromTheBrowserItself(t *testing.T) {
	th := newIdentityTestHub(t)
	f := newFakeIdentity(t, th.hubID, 1)
	appCookie, _ := th.join(f, th.invite(1), "ada@example.com", "laptop")

	// A link or redirect from any page is refused, and the code is burned: someone can't send you
	// their own code to sign your browser in to their account.
	for _, site := range []string{"cross-site", "same-site", "same-origin"} {
		code := th.webHandoffCode(appCookie)
		th.refused(code, site, "only works when the Ourchive app opens it")
		th.refused(code, "none", "already used")
	}
}

func TestWebHandoffExpiry(t *testing.T) {
	th := newIdentityTestHub(t)
	f := newFakeIdentity(t, th.hubID, 1)
	appCookie, userID := th.join(f, th.invite(1), "ada@example.com", "laptop")
	now := time.Now().UTC()
	th.app.identitySvc.Now = func() time.Time { return now }

	// Codes last 60 seconds.
	rec := doReq(t, th.h, http.MethodPost, "/api/auth/web-handoff", appCookie, map[string]any{})
	var res struct {
		Code      string    `json:"code"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if d := res.ExpiresAt.Sub(now); d < 59*time.Second || d > 60*time.Second {
		t.Fatalf("expires in %s, want 60s", d)
	}
	now = now.Add(59 * time.Second)
	if c := th.mustOpenInBrowser(res.Code); th.signedInAs(c) != userID {
		t.Fatal("a code inside its window should work")
	}

	// Use after the window: refused, and it's gone for good.
	late := th.webHandoffCode(appCookie)
	now = now.Add(61 * time.Second)
	th.refused(late, "none", "expired")
	th.refused(late, "none", "already used")

	// At most five wait at once; expired ones stop counting.
	for range 5 {
		th.webHandoffCode(appCookie)
	}
	if rec := doReq(t, th.h, http.MethodPost, "/api/auth/web-handoff", appCookie, map[string]any{}); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("sixth waiting code: %d", rec.Code)
	}
	now = now.Add(2 * time.Minute)
	th.webHandoffCode(appCookie)
}

func TestWebHandoffRefusedForADisabledMember(t *testing.T) {
	th := newIdentityTestHub(t)
	f := newFakeIdentity(t, th.hubID, 1)
	appCookie, userID := th.join(f, th.invite(1), "ada@example.com", "laptop")
	code := th.webHandoffCode(appCookie)

	if rec := doReq(t, th.h, http.MethodPost, "/api/users/"+userID+"/disable", th.adm, nil); rec.Code != http.StatusOK {
		t.Fatalf("disable: %d %s", rec.Code, rec.Body.String())
	}
	th.refused(code, "none", "disabled")
	// Disabling ended the app's session, so it can't ask for another code either.
	if rec := doReq(t, th.h, http.MethodPost, "/api/auth/web-handoff", appCookie, map[string]any{}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("code for a disabled member: %d", rec.Code)
	}
}

func TestWebHandoffRefusedForARevokedDevice(t *testing.T) {
	th := newIdentityTestHub(t)
	f := newFakeIdentity(t, th.hubID, 1)
	_, userID := th.join(f, th.invite(1), "ada@example.com", "laptop")
	th.putRoster(f.roster("laptop", "phone"))
	_, laptop := th.signIn(f, "laptop")
	_, phone := th.signIn(f, "phone")

	// The phone signs a browser in, then the admin revokes the phone.
	phoneBrowser := th.mustOpenInBrowser(th.webHandoffCode(phone))
	pending := th.webHandoffCode(phone)
	var phoneID string
	for _, d := range th.identityInfo(userID).Devices {
		if d.Name == "phone" {
			phoneID = d.ID
		}
	}
	if rec := doReq(t, th.h, http.MethodPost, "/api/users/"+userID+"/identity/devices/"+phoneID+"/revoke", th.adm, nil); rec.Code != http.StatusOK {
		t.Fatalf("revoke: %d %s", rec.Code, rec.Body.String())
	}
	th.refused(pending, "none", "revoked")
	if th.signedInAs(phoneBrowser) != "" {
		t.Fatal("revoking the device should sign out the browsers it signed in")
	}
	if rec := doReq(t, th.h, http.MethodPost, "/api/auth/web-handoff", phone, map[string]any{}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("code from a revoked device: %d", rec.Code)
	}

	// Dropping a device from the device list does the same.
	laptopBrowser := th.mustOpenInBrowser(th.webHandoffCode(laptop))
	pending = th.webHandoffCode(laptop)
	th.putRoster(f.roster("tablet"))
	th.refused(pending, "none", "removed from your device list")
	if th.signedInAs(laptopBrowser) != "" {
		t.Fatal("dropping the device should sign out the browsers it signed in")
	}
}

func TestWebHandoffNeedsALinkedIdentity(t *testing.T) {
	th := newIdentityTestHub(t)

	// An account with no identity (a password session) can't ask for a code.
	rec := doReq(t, th.h, http.MethodPost, "/api/auth/web-handoff", th.adm, map[string]any{})
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), hubidentity.CodeIdentitySessionRequired) {
		t.Fatalf("password session: %d %s", rec.Code, rec.Body.String())
	}

	// Unlinking after a code was issued: the code no longer works.
	f := newFakeIdentity(t, th.hubID, 1)
	appCookie, _ := th.join(f, th.invite(1), "ada@example.com", "laptop")
	pending := th.webHandoffCode(appCookie)
	browser := makeSessionCookie(t, th.app.authSvc, th.signedInAsUser(appCookie))
	if rec := doReq(t, th.h, http.MethodPost, "/api/auth/identity/unlink", browser, nil); rec.Code != http.StatusOK {
		t.Fatalf("unlink: %d %s", rec.Code, rec.Body.String())
	}
	th.refused(pending, "none", "revoked")
}

func (th *testHub) signedInAsUser(c *http.Cookie) string {
	th.t.Helper()
	id := th.signedInAs(c)
	if id == "" {
		th.t.Fatal("not signed in")
	}
	return id
}
