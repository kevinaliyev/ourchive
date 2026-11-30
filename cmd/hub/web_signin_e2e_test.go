package main

// End-to-end test for website sign-in with the app (design §10): the app's backend against a real
// hub over HTTP, with hub sessions in a stand-in background service. The app signs a "browser"
// (an HTTP client with its own cookie jar) in to the hub, from the hub menu and from the website's
// ourchive://signin button.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/ourchive/ourchive/internal/auth"
)

// fakeBrowser follows a link the app opened, as the default browser would, and reports who it's
// signed in as afterwards.
type fakeBrowser struct {
	t      *testing.T
	client *http.Client
	hubURL string
}

func newFakeBrowser(t *testing.T, hubURL string) *fakeBrowser {
	jar, _ := cookiejar.New(nil)
	return &fakeBrowser{t: t, hubURL: hubURL, client: &http.Client{
		Jar: jar,
		// Stop at the hub's redirect so the test can check where it points.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// open loads link with the given Sec-Fetch-Site ("none" is what a URL from another program gets)
// and returns where the hub sent the browser.
func (b *fakeBrowser) open(link, site string) *url.URL {
	b.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, link, nil)
	if site != "" {
		req.Header.Set("Sec-Fetch-Site", site)
	}
	resp, err := b.client.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		b.t.Fatalf("%s answered %d", link, resp.StatusCode)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		b.t.Fatal(err)
	}
	return loc
}

func (b *fakeBrowser) signedInEmail() string {
	b.t.Helper()
	resp, err := b.client.Get(b.hubURL + "/api/auth/status")
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	var res struct {
		User *auth.User `json:"user"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&res)
	if res.User == nil {
		return ""
	}
	return res.User.Email
}

// openedSignInLink returns the one link the app handed the browser, checking it goes to the
// saved hub's own /auth/app.
func openedSignInLink(t *testing.T, d *appDevice, hubURL string) string {
	t.Helper()
	opened := d.shell.takeOpened()
	if len(opened) != 1 || !strings.HasPrefix(opened[0], hubURL+"/auth/app?code=") {
		t.Fatalf("opened in the browser: %q", opened)
	}
	return opened[0]
}

func TestWebSignInWithTheAppEndToEnd(t *testing.T) {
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

	a := newAppDevice(t, t.TempDir(), "laptop")
	a.must(http.MethodPost, "/_client/identity/create", map[string]any{
		"display_name": "Ada", "email": "ada@example.com", "password": "correct horse battery",
	}, http.StatusCreated)
	a.must(http.MethodPost, "/_client/identity/join/preview", map[string]any{"input": srv.URL + "/join#" + inv.Code}, http.StatusOK)
	a.must(http.MethodPost, "/_client/identity/join", map[string]any{"choice": "profile"}, http.StatusCreated)
	hubID := a.state().Hubs[0].ID

	// --- From the app: Open in your browser. ---
	a.must(http.MethodPost, "/_client/hubs/"+hubID+"/open-in-browser", nil, http.StatusOK)
	link := openedSignInLink(t, a, srv.URL)
	browser := newFakeBrowser(t, srv.URL)
	if loc := browser.open(link, "none"); loc.String() != webHandoffLanding {
		t.Fatalf("landed on %q", loc)
	}
	if got := browser.signedInEmail(); got != "ada@example.com" {
		t.Fatalf("browser signed in as %q", got)
	}
	// The same link again does nothing.
	again := newFakeBrowser(t, srv.URL)
	if loc := again.open(link, "none"); loc.Query().Get("auth_error") == "" || again.signedInEmail() != "" {
		t.Fatalf("replayed link: %q", loc)
	}
	// A link the app opened but a page forwarded (login CSRF) is refused.
	a.must(http.MethodPost, "/_client/hubs/"+hubID+"/open-in-browser", nil, http.StatusOK)
	forwarded := newFakeBrowser(t, srv.URL)
	if loc := forwarded.open(openedSignInLink(t, a, srv.URL), "cross-site"); loc.Query().Get("auth_error") == "" || forwarded.signedInEmail() != "" {
		t.Fatalf("cross-site link: %q", loc)
	}

	// Without a session the app signs in with its key first.
	a.dropSession(hubID)
	a.must(http.MethodPost, "/_client/hubs/"+hubID+"/open-in-browser", nil, http.StatusOK)
	resigned := newFakeBrowser(t, srv.URL)
	resigned.open(openedSignInLink(t, a, srv.URL), "") // a browser that sends no fetch metadata
	if resigned.signedInEmail() != "ada@example.com" {
		t.Fatal("browser not signed in after the app signed in again")
	}
	// Locked and signed out: the device keys (held by the service) still sign in, without the
	// identity (phase 4), so the browser is signed in all the same.
	a.must(http.MethodPost, "/_client/identity/lock", nil, http.StatusOK)
	a.dropSession(hubID)
	a.must(http.MethodPost, "/_client/hubs/"+hubID+"/open-in-browser", nil, http.StatusOK)
	lockedBrowser := newFakeBrowser(t, srv.URL)
	lockedBrowser.open(openedSignInLink(t, a, srv.URL), "none")
	if lockedBrowser.signedInEmail() != "ada@example.com" {
		t.Fatal("browser not signed in by a locked app")
	}
	a.must(http.MethodPost, "/_client/identity/unlock", map[string]any{"password": "correct horse battery"}, http.StatusOK)
	waitFor(t, "signed in after unlock", func() bool { return a.signedInEmail() == "ada@example.com" })

	// --- From the website: Sign in with the Ourchive app (ourchive://signin). ---
	if err := a.core.HandleDeepLink("ourchive://signin?hub=" + url.QueryEscape(srv.URL)); err != nil {
		t.Fatal(err)
	}
	pw := a.state().PendingWebSignIn
	if pw == nil || pw.HubID != hubID || pw.Problem != "" || pw.HubName != "test-hub" {
		t.Fatalf("pending web sign-in = %+v", pw)
	}
	if opened := a.shell.takeOpened(); len(opened) != 0 {
		t.Fatalf("the link alone opened %q", opened)
	}
	a.must(http.MethodPost, "/_client/web-sign-in", map[string]any{"accept": true}, http.StatusOK)
	if a.state().PendingWebSignIn != nil {
		t.Fatal("the prompt should close")
	}
	web := newFakeBrowser(t, srv.URL)
	web.open(openedSignInLink(t, a, srv.URL), "none")
	if web.signedInEmail() != "ada@example.com" {
		t.Fatal("website button: browser not signed in")
	}

	// Declining does nothing.
	_ = a.core.HandleDeepLink("ourchive://signin?hub=" + url.QueryEscape(srv.URL))
	a.must(http.MethodPost, "/_client/web-sign-in", map[string]any{"accept": false}, http.StatusOK)
	if opened := a.shell.takeOpened(); len(opened) != 0 || a.state().PendingWebSignIn != nil {
		t.Fatalf("declined: opened %q", opened)
	}

	// A hub this app doesn't have: the prompt explains, and nothing is opened.
	if err := a.core.HandleDeepLink("ourchive://signin?hub=http%3A%2F%2Flocalhost%3A1"); err != nil {
		t.Fatal(err)
	}
	if pw := a.state().PendingWebSignIn; pw == nil || pw.HubID != "" || !strings.Contains(pw.Problem, "doesn't have localhost:1") {
		t.Fatalf("unknown hub prompt = %+v", pw)
	}
	if code, _ := a.do(http.MethodPost, "/_client/web-sign-in", map[string]any{"accept": true}); code == http.StatusOK {
		t.Fatal("accepting a request the app can't do should fail")
	}
	// A page can't send the browser anywhere else: only http(s) hub addresses parse at all.
	if err := a.core.HandleDeepLink("ourchive://signin?hub=javascript%3Aalert(1)"); err == nil {
		t.Fatal("a non-hub address was accepted")
	}

	// --- A saved hub the identity isn't linked to. ---
	c := newAppDevice(t, t.TempDir(), "tablet")
	c.must(http.MethodPost, "/_client/identity/create", map[string]any{"display_name": "Cy", "email": "cy@example.com", "password": "another long password"}, http.StatusCreated)
	other := c.must(http.MethodPost, "/_client/hubs", map[string]any{"url": srv.URL, "activate": true}, http.StatusCreated)
	if code, out := c.do(http.MethodPost, "/_client/hubs/"+other["id"].(string)+"/open-in-browser", nil); code == http.StatusOK || !strings.Contains(out["error"].(string), "isn't linked") {
		t.Fatalf("unlinked hub: %d %v", code, out)
	}
	_ = c.core.HandleDeepLink("ourchive://signin?hub=" + url.QueryEscape(srv.URL))
	if pw := c.state().PendingWebSignIn; pw == nil || !strings.Contains(pw.Problem, "isn't linked") {
		t.Fatalf("unlinked hub prompt = %+v", pw)
	}
	if opened := c.shell.takeOpened(); len(opened) != 0 {
		t.Fatalf("unlinked app opened %q", opened)
	}
}
