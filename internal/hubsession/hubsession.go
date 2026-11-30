// Package hubsession holds the desktop app's hub sessions and the proxy that uses them: the role
// a browser's cookie jar plays for the website (design §10).
//
// The app's background service owns both and offers them over the local socket (Register). The
// window forwards its webview's /api and /downloads calls there and keeps a token-free list of
// which hubs are signed in (Remote). Without the app's service, the window runs the same store
// and proxy itself (Local).
package hubsession

import (
	"context"
	"net/http"
	"time"
)

// CookieName must match auth.SessionCookieName on the hub.
const CookieName = "ourchive_session"

// Headers between the window and the service's proxy. The service removes any a hub sends, and
// the window removes them before the webview sees a response.
const (
	// HeaderHub names the hub a proxied request is for (a normalized hub address).
	HeaderHub = "X-Ourchive-Hub"
	// HeaderSession reports a session the proxy captured from a response: "set <unix expiry>"
	// (0 when the session has no expiry) or "cleared".
	HeaderSession = "X-Ourchive-Session"
	// HeaderUnreachable carries the error when the hub couldn't be reached.
	HeaderUnreachable = "X-Ourchive-Unreachable"
)

// Entry is one hub's session. Lists leave Token empty.
type Entry struct {
	HubURL  string    `json:"hub_url"`
	Token   string    `json:"token,omitempty"`
	Expires time.Time `json:"expires,omitempty"`
}

// Hooks report what proxied requests noticed. Either may be nil.
type Hooks struct {
	// Changed runs after a proxied response signed in to or out of a hub.
	Changed func()
	// Unreachable runs when a hub couldn't be reached for a proxied request.
	Unreachable func(hubURL string, err error)
	// Unauthorized runs when a hub answers 401 to a request that carried its session: the
	// session ended on the hub before its expiry. Only the process that keeps the sessions
	// reports it (the service, or the window without one).
	Unauthorized func(hubURL string)
}

// Sessions is the app's view of its hub sessions, wherever they are kept.
type Sessions interface {
	// SignedIn reports whether hubURL has an unexpired session. It never blocks on the service.
	SignedIn(hubURL string) bool
	// Token returns hubURL's session, for the few calls that send it themselves.
	Token(ctx context.Context, hubURL string) (string, bool)
	// Set saves hubURL's session. A zero expires means "until the hub rejects it".
	Set(ctx context.Context, hubURL, token string, expires time.Time) error
	// Clear forgets hubURL's session.
	Clear(ctx context.Context, hubURL string) error
	// Import saves entries for hubs that have no session yet.
	Import(ctx context.Context, entries []Entry) error
	// Refresh reloads which hubs are signed in, after a sign-in made elsewhere (the service's
	// key sign-in). Sessions kept in this process have nothing to reload.
	Refresh(ctx context.Context) error
	// Proxy serves r against hubURL with its session attached.
	Proxy(w http.ResponseWriter, r *http.Request, hubURL string)
	// SetHooks sets what the proxy reports to. Call it before the first request.
	SetHooks(Hooks)
}

// stripRequest removes what the webview sends about itself (its cookies, origin and fetch
// metadata describe the app, not the hub) and the internal headers, before a request goes on.
func stripRequest(h http.Header) {
	for _, k := range []string{
		"Cookie", "Origin", "Referer", "Sec-Fetch-Site", "Sec-Fetch-Mode", "Sec-Fetch-Dest", "Sec-Fetch-User",
		HeaderHub, HeaderSession, HeaderUnreachable,
	} {
		h.Del(k)
	}
}

// lockDown makes a hub's response safe to show in the app's origin: nothing a hub returns may run
// script there, where it could call the /_client bridge, and no cookie reaches the webview. The
// hub's own policy is replaced, not kept: a hostile hub could otherwise send a permissive one
// with an HTML file.
func lockDown(h http.Header) {
	h.Del("Set-Cookie")
	h.Del("Content-Security-Policy-Report-Only")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("X-Content-Type-Options", "nosniff")
}
