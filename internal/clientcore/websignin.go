package clientcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ourchive/ourchive/internal/clientidentity"
	"github.com/ourchive/ourchive/internal/hubaddr"
	"github.com/ourchive/ourchive/internal/hubsession"
)

// Website sign-in with the app (design §10, "Website sign-in with the app"): the app is the key.
// It asks a hub for a one-time code over the session its device key opened, and opens
// <hub>/auth/app?code=… in the default browser, which lands signed in. It's the reverse of
// BeginBrowserSignIn.

// webSignInTTL is how long an ourchive://signin request waits for the user's click.
const webSignInTTL = 2 * time.Minute

// codeIdentitySessionRequired matches hubidentity.CodeIdentitySessionRequired: the session the app
// holds wasn't opened with its key (a password sign-in, say).
const codeIdentitySessionRequired = "identity_session_required"

// errNeedsKeySession means the app has no session for the hub that its key opened.
var errNeedsKeySession = errors.New("no key session")

type pendingWebSignIn struct {
	HubID      string
	HubURL     string
	Problem    string
	ReceivedAt time.Time
}

// PendingWebSignInView is an ourchive://signin request from a hub's website, waiting for the user
// to confirm in the app. With Problem set, the app can't do it and the prompt only explains why.
type PendingWebSignInView struct {
	HubID      string    `json:"hub_id,omitempty"`
	HubURL     string    `json:"hub_url"`
	HubName    string    `json:"hub_name,omitempty"`
	Problem    string    `json:"problem,omitempty"`
	ReceivedAt time.Time `json:"received_at"`
}

// identityOn reports whether this device's identity is on hub: from the identity when it's
// unlocked, else from the mark in the hub list.
func (c *Core) identityOn(hub Hub) bool {
	if c.ident == nil {
		return false
	}
	if c.ident.Unlocked() {
		_, ok := c.ident.MembershipByURL(hub.URL)
		return ok
	}
	return hub.Identity
}

// OpenInBrowser signs the default browser in to hub with this device's identity: it asks the hub
// for a one-time code over the app's key session and opens <hub>/auth/app?code=…. The address is
// always the saved hub's own. Without a usable key session it signs in with the key first, which
// needs the identity unlocked.
func (c *Core) OpenInBrowser(ctx context.Context, hubID string) error {
	hub, ok := c.hubs.Get(hubID)
	if !ok {
		return ErrUnknownHub
	}
	if !c.identityOn(hub) {
		return fmt.Errorf("your identity isn't linked to your account on %s", hub.Name)
	}
	code, err := c.requestWebCode(ctx, hub)
	if errors.Is(err, errNeedsKeySession) {
		if !c.ident.Unlocked() && (c.device == nil || !c.device.Has(hub.URL)) {
			return errors.New("unlock your identity first, then try again")
		}
		if err := c.identitySignIn(ctx, hub); err != nil {
			return err
		}
		code, err = c.requestWebCode(ctx, hub)
	}
	if errors.Is(err, errNeedsKeySession) {
		return fmt.Errorf("%s didn't accept this app's sign-in for the browser; try again", hub.Name)
	}
	if err != nil {
		return err
	}
	return c.shell.OpenExternal(hub.URL + "/auth/app?code=" + url.QueryEscape(code))
}

// requestWebCode asks hub for a one-time web sign-in code with the app's session. It returns
// errNeedsKeySession when there is no session, it expired, or no key opened it.
func (c *Core) requestWebCode(ctx context.Context, hub Hub) (string, error) {
	token, ok := c.sessions.Token(ctx, hub.URL)
	if !ok {
		return "", errNeedsKeySession
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, hub.URL+"/api/auth/web-handoff", strings.NewReader("{}"))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: hubsession.CookieName, Value: token})
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("could not reach %s: %w", hub.Name, err)
	}
	defer resp.Body.Close()
	// {code, expires_at} on success; {error, code} on failure, where code names the failure.
	var res struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&res)
	switch {
	case resp.StatusCode == http.StatusOK && res.Code != "":
		return res.Code, nil
	case resp.StatusCode == http.StatusOK:
		return "", errors.New("unexpected answer from " + hub.Name)
	case resp.StatusCode == http.StatusUnauthorized,
		resp.StatusCode == http.StatusForbidden && res.Code == codeIdentitySessionRequired:
		return "", errNeedsKeySession
	case resp.StatusCode == http.StatusNotFound, resp.StatusCode == http.StatusMethodNotAllowed:
		return "", fmt.Errorf("%s can't sign browsers in from the app yet; ask its admin to update it", hub.Name)
	}
	if res.Error == "" {
		res.Error = resp.Status
	}
	return "", fmt.Errorf("%s refused: %s", hub.Name, res.Error)
}

// queueWebSignIn handles ourchive://signin?hub=…, the website's "Sign in with the Ourchive app"
// button. It never signs in by itself: it holds the request for the user to confirm in the app,
// or explains why the app can't (the hub isn't saved, or the identity isn't on it). The link only
// picks which saved hub; the browser is always sent to that hub's own address.
func (c *Core) queueWebSignIn(raw string) error {
	if c.ident == nil {
		return errors.New("this build can't sign in with an identity")
	}
	norm, err := hubaddr.Normalize(raw)
	if err != nil {
		return err
	}
	p := &pendingWebSignIn{HubURL: norm, ReceivedAt: time.Now()}
	hub, saved := c.hubs.FindByURL(norm)
	switch {
	case !saved:
		p.Problem = "This app doesn't have " + defaultHubName(norm) + " yet. Add it with Add hub, sign in, then press the button on the website again."
	case c.ident.Status().State == clientidentity.StateNone:
		p.HubID = hub.ID
		p.Problem = "Set up your identity in this app first. Your identity is the key the app signs you in with."
	case !c.identityOn(hub):
		p.HubID = hub.ID
		p.Problem = "Your identity isn't linked to your account on " + hub.Name + ". Sign in to " + hub.Name + " in the app and choose Link, then try again."
	default:
		p.HubID = hub.ID
	}
	c.mu.Lock()
	c.webSignIn = p
	c.mu.Unlock()
	c.changed()
	return nil
}

// webSignInViewLocked returns the live ourchive://signin request for State; c.mu must be held.
func (c *Core) webSignInViewLocked(now time.Time) *PendingWebSignInView {
	p := c.webSignIn
	if p == nil || now.Sub(p.ReceivedAt) > webSignInTTL {
		return nil
	}
	v := &PendingWebSignInView{HubID: p.HubID, HubURL: p.HubURL, Problem: p.Problem, ReceivedAt: p.ReceivedAt}
	if hub, ok := c.hubs.Get(p.HubID); ok {
		v.HubName = hub.Name
	}
	return v
}

// answerWebSignIn is the user's answer to an ourchive://signin request.
func (c *Core) answerWebSignIn(ctx context.Context, accept bool) error {
	c.mu.Lock()
	p := c.webSignIn
	c.webSignIn = nil
	c.mu.Unlock()
	c.changed()
	if !accept {
		return nil
	}
	if p == nil || time.Since(p.ReceivedAt) > webSignInTTL {
		return errors.New("this request expired; press the button on the website again")
	}
	if p.Problem != "" {
		return errors.New(p.Problem)
	}
	return c.OpenInBrowser(ctx, p.HubID)
}

// webSignInStatus maps OpenInBrowser errors to bridge statuses.
func webSignInStatus(err error) int {
	if errors.Is(err, ErrUnknownHub) {
		return http.StatusNotFound
	}
	return identityStatus(err)
}
