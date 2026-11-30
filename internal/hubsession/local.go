package hubsession

import (
	"context"
	"net/http"
	"time"
)

// Local keeps sessions in this process: the window when the app's service doesn't run, and
// phones. It is the same store and proxy the service uses.
type Local struct {
	store *Store
	proxy *Proxy
}

// NewLocal returns sessions kept in store.
func NewLocal(store *Store, opts ProxyOptions) *Local {
	return &Local{store: store, proxy: NewProxy(store, opts)}
}

func (l *Local) SignedIn(hubURL string) bool {
	_, ok := l.store.Token(hubURL)
	return ok
}

func (l *Local) Token(_ context.Context, hubURL string) (string, bool) { return l.store.Token(hubURL) }

func (l *Local) Set(_ context.Context, hubURL, token string, expires time.Time) error {
	return l.store.Set(hubURL, token, expires)
}

func (l *Local) Clear(_ context.Context, hubURL string) error { return l.store.Clear(hubURL) }

func (l *Local) Import(_ context.Context, entries []Entry) error {
	_, err := l.store.Import(entries)
	return err
}

func (l *Local) Proxy(w http.ResponseWriter, r *http.Request, hubURL string) {
	l.proxy.Serve(w, r, hubURL)
}

func (l *Local) Refresh(context.Context) error { return nil }

func (l *Local) SetHooks(h Hooks) { l.proxy.SetHooks(h) }

// Store is the store these sessions are kept in, for the key sign-in that runs beside them.
func (l *Local) Store() *Store { return l.store }
