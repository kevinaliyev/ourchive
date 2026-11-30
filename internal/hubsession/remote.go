package hubsession

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync"
	"sync/atomic"
	"time"
)

// Link is the window's connection to the service: calls on its control connection, and new
// connections switched to the proxy.
type Link interface {
	Call(ctx context.Context, method string, params, result any) error
	DialProxy(ctx context.Context) (net.Conn, error)
}

// serviceHost is the Host the window's requests to the service carry; the service ignores it.
const serviceHost = "ourchive-service"

type remoteHubKey struct{}

// Remote is the window's view of the sessions the service keeps. It holds no tokens: it knows
// which hubs are signed in, forwards proxied requests to the service, and asks the service for a
// token only when a caller needs one.
type Remote struct {
	link      Link
	transport *http.Transport
	rp        *httputil.ReverseProxy
	hooks     atomic.Pointer[Hooks]
	now       func() time.Time

	mu     sync.Mutex
	signed map[string]time.Time // hub address -> expiry (zero: none)
}

// NewRemote returns sessions kept by the service at the other end of link. Call Refresh once
// connected, and again after every reconnect.
func NewRemote(link Link) *Remote {
	r := &Remote{link: link, now: time.Now, signed: map[string]time.Time{}}
	r.hooks.Store(&Hooks{})
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return link.DialProxy(ctx) },
		// Every request goes to the one service, so keep as many idle connections as requests the
		// webview runs at once.
		MaxIdleConns:        16,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     90 * time.Second,
		// Pass the webview's Accept-Encoding through untouched; the hub's encoding comes back as is.
		DisableCompression: true,
	}
	r.transport = transport
	r.rp = &httputil.ReverseProxy{
		Transport:     transport,
		FlushInterval: -1,
		ErrorLog:      proxyErrorLog,
		Rewrite: func(pr *httputil.ProxyRequest) {
			hubURL := pr.In.Context().Value(remoteHubKey{}).(string)
			pr.SetURL(&url.URL{Scheme: "http", Host: serviceHost})
			pr.Out.Host = serviceHost
			stripRequest(pr.Out.Header)
			pr.Out.Header.Set(HeaderHub, hubURL)
		},
		ModifyResponse: func(resp *http.Response) error {
			hubURL, _ := resp.Request.Context().Value(remoteHubKey{}).(string)
			if v := resp.Header.Get(HeaderSession); v != "" {
				if signedIn, exp, ok := parseReport(v); ok {
					r.remember(hubURL, signedIn, exp)
					if h := r.hooks.Load().Changed; h != nil {
						h()
					}
				}
			}
			if v := resp.Header.Get(HeaderUnreachable); v != "" {
				if h := r.hooks.Load().Unreachable; h != nil {
					h(hubURL, errors.New(v))
				}
			}
			resp.Header.Del(HeaderSession)
			resp.Header.Del(HeaderUnreachable)
			lockDown(resp.Header)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, req *http.Request, err error) {
			if errors.Is(err, context.Canceled) {
				return
			}
			// The service, not the hub, failed: don't mark the hub unreachable.
			writeError(w, http.StatusBadGateway, "the background service didn't answer: "+err.Error())
		},
	}
	return r
}

// Refresh reloads which hubs are signed in from the service. Proxy connections kept open to an
// earlier service are dropped.
func (r *Remote) Refresh(ctx context.Context) error {
	r.transport.CloseIdleConnections()
	var list []Entry
	if err := r.link.Call(ctx, MethodList, nil, &list); err != nil {
		return err
	}
	signed := make(map[string]time.Time, len(list))
	for _, e := range list {
		signed[e.HubURL] = e.Expires
	}
	r.mu.Lock()
	r.signed = signed
	r.mu.Unlock()
	return nil
}

func (r *Remote) remember(hubURL string, signedIn bool, expires time.Time) {
	k, err := key(hubURL)
	if err != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if signedIn {
		r.signed[k] = expires
	} else {
		delete(r.signed, k)
	}
}

func (r *Remote) SignedIn(hubURL string) bool {
	k, err := key(hubURL)
	if err != nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	exp, ok := r.signed[k]
	return ok && (exp.IsZero() || r.now().Before(exp))
}

func (r *Remote) Token(ctx context.Context, hubURL string) (string, bool) {
	var res struct {
		Token string `json:"token"`
	}
	if err := r.link.Call(ctx, MethodToken, map[string]string{"hub_url": hubURL}, &res); err != nil || res.Token == "" {
		return "", false
	}
	return res.Token, true
}

func (r *Remote) Set(ctx context.Context, hubURL, token string, expires time.Time) error {
	if err := r.link.Call(ctx, MethodSet, map[string]any{"hub_url": hubURL, "token": token, "expires": expires}, nil); err != nil {
		return err
	}
	r.remember(hubURL, true, expires)
	return nil
}

func (r *Remote) Clear(ctx context.Context, hubURL string) error {
	if err := r.link.Call(ctx, MethodClear, map[string]string{"hub_url": hubURL}, nil); err != nil {
		return err
	}
	r.remember(hubURL, false, time.Time{})
	return nil
}

func (r *Remote) Import(ctx context.Context, entries []Entry) error {
	if err := r.link.Call(ctx, MethodImport, map[string]any{"sessions": entries}, nil); err != nil {
		return err
	}
	return r.Refresh(ctx)
}

func (r *Remote) Proxy(w http.ResponseWriter, req *http.Request, hubURL string) {
	r.rp.ServeHTTP(w, req.WithContext(context.WithValue(req.Context(), remoteHubKey{}, hubURL)))
}

func (r *Remote) SetHooks(h Hooks) { r.hooks.Store(&h) }

// Notify reports a change the service made by itself (a key sign-in, say) to the Changed hook,
// after a Refresh.
func (r *Remote) Notify() {
	if h := r.hooks.Load().Changed; h != nil {
		h()
	}
}
