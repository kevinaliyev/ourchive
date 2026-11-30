package hubsession

import (
	"context"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ourchive/ourchive/internal/hubaddr"
	"github.com/ourchive/ourchive/internal/ipc"
)

// Methods the service offers over internal/ipc (protocol version 1):
//
//	sessions                                  -> [{hub_url, expires}]  (no tokens)
//	sessions.token  {hub_url}                 -> {token}               ("" when there is none)
//	sessions.set    {hub_url, token, expires} -> {"ok": true}
//	sessions.clear  {hub_url}                 -> {"ok": true}
//	sessions.import {sessions: [Entry]}       -> {"imported": n}
//	proxy                                     switches the connection to HTTP (HeaderHub names the hub)
const (
	MethodList   = "sessions"
	MethodToken  = "sessions.token"
	MethodSet    = "sessions.set"
	MethodClear  = "sessions.clear"
	MethodImport = "sessions.import"
	MethodProxy  = "proxy"
)

// Register adds the session methods and the proxy to srv. The proxy reports captured sessions
// and unreachable hubs in response headers, so the window hears about them. Its HTTP server
// stops when ctx ends. It returns the proxy, for the service's own hooks.
func Register(ctx context.Context, srv *ipc.Server, store *Store, opts ProxyOptions) *Proxy {
	opts.Report = true
	proxy := NewProxy(store, opts)
	type hubReq struct {
		HubURL  string    `json:"hub_url"`
		Token   string    `json:"token"`
		Expires time.Time `json:"expires"`
	}
	decode := func(params json.RawMessage) (hubReq, error) {
		var req hubReq
		if err := json.Unmarshal(params, &req); err != nil || req.HubURL == "" {
			return req, &ipc.Error{Code: ipc.CodeBadRequest, Message: "params must include hub_url"}
		}
		return req, nil
	}
	srv.Handle(MethodList, func(context.Context, *ipc.Conn, json.RawMessage) (any, error) {
		return store.List(), nil
	})
	srv.Handle(MethodToken, func(_ context.Context, _ *ipc.Conn, params json.RawMessage) (any, error) {
		req, err := decode(params)
		if err != nil {
			return nil, err
		}
		token, _ := store.Token(req.HubURL)
		return map[string]string{"token": token}, nil
	})
	srv.Handle(MethodSet, func(_ context.Context, _ *ipc.Conn, params json.RawMessage) (any, error) {
		req, err := decode(params)
		if err != nil {
			return nil, err
		}
		if err := store.Set(req.HubURL, req.Token, req.Expires); err != nil {
			return nil, &ipc.Error{Code: ipc.CodeBadRequest, Message: err.Error()}
		}
		return map[string]bool{"ok": true}, nil
	})
	srv.Handle(MethodClear, func(_ context.Context, _ *ipc.Conn, params json.RawMessage) (any, error) {
		req, err := decode(params)
		if err != nil {
			return nil, err
		}
		if err := store.Clear(req.HubURL); err != nil {
			return nil, &ipc.Error{Code: ipc.CodeBadRequest, Message: err.Error()}
		}
		return map[string]bool{"ok": true}, nil
	})
	srv.Handle(MethodImport, func(_ context.Context, _ *ipc.Conn, params json.RawMessage) (any, error) {
		var req struct {
			Sessions []Entry `json:"sessions"`
		}
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ipc.Error{Code: ipc.CodeBadRequest, Message: "params must be {\"sessions\": […]}"}
		}
		n, err := store.Import(req.Sessions)
		if err != nil {
			return nil, err
		}
		return map[string]int{"imported": n}, nil
	})

	l := newConnListener()
	hs := &http.Server{
		Handler:           serviceHandler(proxy),
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          log.New(log.Writer(), "hub proxy: ", log.LstdFlags),
	}
	go func() { _ = hs.Serve(l) }()
	context.AfterFunc(ctx, func() { _ = hs.Close() })
	srv.HandleUpgrade(MethodProxy, func(ctx context.Context, conn net.Conn) {
		tc := &trackedConn{Conn: conn, closed: make(chan struct{})}
		if !l.push(ctx, tc) {
			return
		}
		select {
		case <-tc.closed:
		case <-ctx.Done():
		}
	})
	return proxy
}

// serviceHandler checks what the window asked for before proxying it: a hub address the app
// accepts, and only the paths the window forwards.
func serviceHandler(p *Proxy) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := r.Header.Get(HeaderHub)
		hubURL, err := hubaddr.Normalize(raw)
		if raw == "" || err != nil {
			writeError(w, http.StatusBadRequest, "the proxy needs a valid "+HeaderHub+" header")
			return
		}
		if !forwardable(r.URL.Path) {
			writeError(w, http.StatusNotFound, "the proxy only forwards /api/ and /downloads/")
			return
		}
		p.Serve(w, r, hubURL)
	})
}

// forwardable reports whether path is under /api/ or /downloads/ and stays there: no "." or ".."
// segment that the hub would resolve to a page outside them.
func forwardable(path string) bool {
	if !strings.HasPrefix(path, "/api/") && !strings.HasPrefix(path, "/downloads/") {
		return false
	}
	for _, seg := range strings.Split(path, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// connListener hands connections switched to the proxy to one http.Server.
type connListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func newConnListener() *connListener {
	return &connListener{conns: make(chan net.Conn), done: make(chan struct{})}
}

func (l *connListener) push(ctx context.Context, c net.Conn) bool {
	select {
	case l.conns <- c:
		return true
	case <-l.done:
		return false
	case <-ctx.Done():
		return false
	}
}

func (l *connListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *connListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *connListener) Addr() net.Addr { return proxyAddr{} }

type proxyAddr struct{}

func (proxyAddr) Network() string { return "ipc" }
func (proxyAddr) String() string  { return MethodProxy }

// trackedConn says when the HTTP server is done with a connection.
type trackedConn struct {
	net.Conn
	once   sync.Once
	closed chan struct{}
}

func (c *trackedConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}
