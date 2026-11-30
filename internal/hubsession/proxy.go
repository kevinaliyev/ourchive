package hubsession

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// ProxyOptions configures NewProxy.
type ProxyOptions struct {
	// Transport reaches hubs. Nil means a clone of http.DefaultTransport.
	Transport http.RoundTripper
	// ClientVersion is sent to hubs as X-Ourchive-Client.
	ClientVersion string
	// Report also puts captured sessions and unreachable hubs in response headers
	// (HeaderSession, HeaderUnreachable) for the window. The service sets it.
	Report bool
}

type hubKey struct{}

// Proxy forwards requests to a hub with that hub's session attached. Set-Cookie responses update
// the Store instead of reaching the webview.
type Proxy struct {
	store *Store
	opts  ProxyOptions
	rp    *httputil.ReverseProxy
	hooks atomic.Pointer[Hooks]
}

// NewProxy returns a proxy that keeps its sessions in store.
func NewProxy(store *Store, opts ProxyOptions) *Proxy {
	transport := opts.Transport
	if transport == nil {
		transport = http.DefaultTransport.(*http.Transport).Clone()
	}
	p := &Proxy{store: store, opts: opts}
	p.hooks.Store(&Hooks{})
	p.rp = &httputil.ReverseProxy{
		Transport:     transport,
		FlushInterval: -1, // stream SSE (/api/events) and large downloads immediately
		ErrorLog:      proxyErrorLog,
		Rewrite: func(pr *httputil.ProxyRequest) {
			hubURL := pr.In.Context().Value(hubKey{}).(string)
			target, _ := url.Parse(hubURL)
			pr.SetURL(target)
			pr.Out.Host = target.Host
			stripRequest(pr.Out.Header)
			if token, ok := store.Token(hubURL); ok {
				pr.Out.AddCookie(&http.Cookie{Name: CookieName, Value: token})
			}
			pr.Out.Header.Set("X-Ourchive-Client", opts.ClientVersion)
		},
		ModifyResponse: func(resp *http.Response) error {
			hubURL, _ := resp.Request.Context().Value(hubKey{}).(string)
			// A hub must not be able to speak for the service.
			resp.Header.Del(HeaderSession)
			resp.Header.Del(HeaderUnreachable)
			if resp.StatusCode == http.StatusUnauthorized && sentSession(resp.Request) {
				if h := p.hooks.Load().Unauthorized; h != nil && hubURL != "" {
					h(hubURL)
				}
			}
			if report, changed := p.capture(hubURL, resp); changed {
				if opts.Report {
					resp.Header.Set(HeaderSession, report)
				}
				if h := p.hooks.Load().Changed; h != nil {
					h()
				}
			}
			rewriteLocation(hubURL, resp)
			lockDown(resp.Header)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, context.Canceled) {
				return
			}
			hubURL, _ := r.Context().Value(hubKey{}).(string)
			if h := p.hooks.Load().Unreachable; h != nil {
				h(hubURL, err)
			}
			msg := "could not reach " + hostOf(hubURL) + ": " + err.Error()
			if opts.Report {
				w.Header().Set(HeaderUnreachable, oneLine(err.Error()))
			}
			writeError(w, http.StatusBadGateway, msg)
		},
	}
	return p
}

// SetHooks sets what the proxy reports to.
func (p *Proxy) SetHooks(h Hooks) { p.hooks.Store(&h) }

// Serve forwards r to hubURL, a normalized hub address.
func (p *Proxy) Serve(w http.ResponseWriter, r *http.Request, hubURL string) {
	p.rp.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), hubKey{}, hubURL)))
}

// capture records the hub's session cookie (sign-in) or its removal (sign-out). report is what
// HeaderSession says about the last change.
func (p *Proxy) capture(hubURL string, resp *http.Response) (report string, changed bool) {
	if hubURL == "" {
		return "", false
	}
	for _, ck := range resp.Cookies() {
		if ck.Name != CookieName {
			continue
		}
		expired := ck.Value == "" || ck.MaxAge < 0 || (!ck.Expires.IsZero() && ck.Expires.Before(time.Now()))
		if expired {
			// The user signed out in the hub's UI: key sign-in must not undo that.
			_ = p.store.SignOut(hubURL)
			report, changed = "cleared", true
			continue
		}
		exp := ck.Expires
		if ck.MaxAge > 0 {
			exp = time.Now().Add(time.Duration(ck.MaxAge) * time.Second)
		}
		if err := p.store.Set(hubURL, ck.Value, exp); err != nil {
			continue
		}
		unix := int64(0)
		if !exp.IsZero() {
			unix = exp.Unix()
		}
		report, changed = "set "+strconv.FormatInt(unix, 10), true
	}
	return report, changed
}

// sentSession reports whether an outgoing request carried a hub session.
func sentSession(r *http.Request) bool {
	if r == nil {
		return false
	}
	ck, err := r.Cookie(CookieName)
	return err == nil && ck.Value != ""
}

// parseReport reads HeaderSession: whether the hub is now signed in, and until when.
func parseReport(v string) (signedIn bool, expires time.Time, ok bool) {
	if v == "cleared" {
		return false, time.Time{}, true
	}
	rest, found := strings.CutPrefix(v, "set ")
	if !found {
		return false, time.Time{}, false
	}
	unix, err := strconv.ParseInt(rest, 10, 64)
	if err != nil {
		return false, time.Time{}, false
	}
	if unix > 0 {
		expires = time.Unix(unix, 0).UTC()
	}
	return true, expires, true
}

// rewriteLocation keeps hub redirects inside the app: an absolute Location on the hub's origin
// becomes a relative path. Redirects elsewhere (an identity provider) are left alone; the UI opens
// those through the system browser.
func rewriteLocation(hubURL string, resp *http.Response) {
	loc := resp.Header.Get("Location")
	if loc == "" || hubURL == "" {
		return
	}
	u, err := url.Parse(loc)
	if err != nil || !u.IsAbs() {
		return
	}
	base, _ := url.Parse(hubURL)
	if strings.EqualFold(u.Scheme, base.Scheme) && strings.EqualFold(u.Host, base.Host) {
		rel := u.EscapedPath()
		if rel == "" {
			rel = "/"
		}
		if u.RawQuery != "" {
			rel += "?" + u.RawQuery
		}
		resp.Header.Set("Location", rel)
	}
}

func hostOf(hubURL string) string {
	if u, err := url.Parse(hubURL); err == nil && u.Host != "" {
		return u.Host
	}
	return hubURL
}

// oneLine keeps an error safe for a header value.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	if len(s) > 512 {
		s = s[:512]
	}
	return s
}

func writeError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
