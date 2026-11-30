package devicekeys

import (
	"context"
	"crypto/ed25519"
	"log"
	"sync"
	"time"

	"github.com/ourchive/ourchive/internal/hubsession"
)

// Keys is what the window and the identity use of this install's device keys, wherever they are
// held: a Keeper in this process, or the background service's over the local socket (Remote).
type Keys interface {
	// Ensure makes this install's device secret if there is none yet.
	Ensure(ctx context.Context) error
	// PublicKey returns this device's key for a hub.
	PublicKey(ctx context.Context, hubID string) (ed25519.PublicKey, error)
	// Certify stores this device's certificate for a hub, and signs in to it soon unless it's
	// signed in already or the user signed out of it.
	Certify(ctx context.Context, c Cert) error
	// Forget drops the certificate for the hub at hubURL (the hub was removed from the app).
	Forget(ctx context.Context, hubURL string) error
	// SignIn signs in to hubURL now with the device key, even after a sign-out, and keeps the
	// session where the sessions are kept. It returns the session's expiry.
	SignIn(ctx context.Context, hubURL string) (time.Time, error)
	// Has reports whether this device can sign in to hubURL by itself. It never blocks.
	Has(hubURL string) bool
}

// HubView is one certified hub as the keeper sees it.
type HubView struct {
	HubID     string    `json:"hub_id"`
	URL       string    `json:"url"`
	SignedIn  bool      `json:"signed_in"`
	Expires   time.Time `json:"expires,omitempty"`
	SignedOut bool      `json:"signed_out,omitempty"`
	// Error is the last key sign-in failure, until the next success.
	Error string `json:"error,omitempty"`
}

const (
	// renewBefore is how long before a session ends the keeper replaces it. Hub sessions last
	// 7 days (auth.DefaultSessionTTL).
	renewBefore = 24 * time.Hour
	// tickEvery is how often the keeper looks for sessions to renew.
	tickEvery = 5 * time.Minute
	// firstBackoff and maxBackoff bound the wait after a failed sign-in.
	firstBackoff = 5 * time.Minute
	maxBackoff   = 6 * time.Hour
	// unauthorizedGap limits sign-ins caused by a hub refusing a session it handed out.
	unauthorizedGap = time.Minute
)

type hubState struct {
	next    time.Time     // no automatic sign-in before this
	backoff time.Duration // the wait after the next failure
	err     string
	stale   bool      // the hub refused the stored session
	forced  time.Time // last time stale was set
}

// Keeper keeps every certified hub signed in: it signs in when a hub has no session or its
// session ends within a day, and leaves alone hubs the user signed out of. Sessions go in store,
// the same one the proxy uses.
type Keeper struct {
	ring  *Keyring
	store *hubsession.Store
	now   func() time.Time
	kick  chan struct{}

	mu     sync.Mutex
	state  map[string]*hubState // by hub ID
	nextID int
	subs   map[int]func()
}

// NewKeeper keeps sessions for ring's certificates in store. Call Run to start it.
func NewKeeper(ring *Keyring, store *hubsession.Store) *Keeper {
	k := &Keeper{ring: ring, store: store, now: ring.now, kick: make(chan struct{}, 1), state: map[string]*hubState{}, subs: map[int]func(){}}
	store.Watch(k.notify)
	return k
}

// Run signs in to due hubs at start, every few minutes, and whenever kicked, until ctx ends.
func (k *Keeper) Run(ctx context.Context) {
	t := time.NewTicker(tickEvery)
	defer t.Stop()
	for {
		k.renewDue(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-k.kick:
		}
	}
}

// Kick asks Run to look for due hubs now.
func (k *Keeper) Kick() {
	select {
	case k.kick <- struct{}{}:
	default:
	}
}

// Watch calls fn after sessions or certificates change. The returned func stops it.
func (k *Keeper) Watch(fn func()) func() {
	k.mu.Lock()
	id := k.nextID
	k.nextID++
	k.subs[id] = fn
	k.mu.Unlock()
	return func() {
		k.mu.Lock()
		delete(k.subs, id)
		k.mu.Unlock()
	}
}

func (k *Keeper) notify() {
	k.mu.Lock()
	fns := make([]func(), 0, len(k.subs))
	for _, fn := range k.subs {
		fns = append(fns, fn)
	}
	k.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

// Unauthorized is the proxy's report that a hub refused a session it handed out (it ended early,
// or the hub was reset). The keeper signs in again, at most once a minute per hub.
func (k *Keeper) Unauthorized(hubURL string) {
	c, ok := k.ring.CertFor(hubURL)
	if !ok {
		return
	}
	k.mu.Lock()
	st := k.stateLocked(c.HubID)
	now := k.now()
	if now.Sub(st.forced) < unauthorizedGap {
		k.mu.Unlock()
		return
	}
	st.stale, st.forced = true, now
	k.mu.Unlock()
	k.Kick()
}

func (k *Keeper) stateLocked(hubID string) *hubState {
	st := k.state[hubID]
	if st == nil {
		st = &hubState{backoff: firstBackoff}
		k.state[hubID] = st
	}
	return st
}

// due reports whether the keeper should sign in to c now.
func (k *Keeper) due(c Cert, now time.Time) bool {
	if k.store.SignedOut(c.URL) {
		return false
	}
	k.mu.Lock()
	st := k.stateLocked(c.HubID)
	stale, next := st.stale, st.next
	k.mu.Unlock()
	if now.Before(next) {
		return false
	}
	if stale {
		return true
	}
	exp, ok := k.store.Expires(c.URL)
	if !ok {
		return true
	}
	return !exp.IsZero() && exp.Sub(now) < renewBefore
}

func (k *Keeper) renewDue(ctx context.Context) {
	for _, c := range k.ring.Certs() {
		if ctx.Err() != nil {
			return
		}
		if !k.due(c, k.now()) {
			continue
		}
		if _, err := k.signIn(ctx, c); err != nil && ctx.Err() == nil {
			k.failed(c, err)
		}
	}
}

// failed records a sign-in failure and backs the hub off.
func (k *Keeper) failed(c Cert, err error) {
	k.mu.Lock()
	st := k.stateLocked(c.HubID)
	wait := st.backoff
	st.next = k.now().Add(wait)
	if st.backoff *= 2; st.backoff > maxBackoff {
		st.backoff = maxBackoff
	}
	changed := st.err != err.Error()
	st.err = err.Error()
	st.stale = false
	k.mu.Unlock()
	if changed {
		log.Printf("key sign-in to %s: %v (trying again in %s)", c.URL, err, wait)
		k.notify()
	}
}

// signIn opens a session for c and keeps it.
func (k *Keeper) signIn(ctx context.Context, c Cert) (time.Time, error) {
	sess, err := k.ring.SignIn(ctx, c.URL)
	if err != nil {
		return time.Time{}, err
	}
	if err := k.store.Set(c.URL, sess.Token, sess.Expires); err != nil {
		return time.Time{}, err
	}
	k.mu.Lock()
	st := k.stateLocked(c.HubID)
	hadErr := st.err != ""
	*st = hubState{backoff: firstBackoff, forced: st.forced}
	k.mu.Unlock()
	if hadErr {
		log.Printf("key sign-in to %s works again", c.URL)
	} else {
		log.Printf("signed in to %s with this device's key (session until %s)", c.URL, sess.Expires.Format(time.RFC3339))
	}
	return sess.Expires, nil
}

// Ensure makes this install's device secret if there is none yet.
func (k *Keeper) Ensure(context.Context) error { return k.ring.Ensure() }

// PublicKey returns this device's key for a hub.
func (k *Keeper) PublicKey(_ context.Context, hubID string) (ed25519.PublicKey, error) {
	return k.ring.PublicKey(hubID)
}

// Certify stores c and signs in to the hub soon if it needs a session.
func (k *Keeper) Certify(_ context.Context, c Cert) error {
	prev, had := k.ring.CertFor(c.URL)
	if err := k.ring.Certify(c); err != nil {
		return err
	}
	k.mu.Lock()
	st := k.stateLocked(c.HubID)
	st.next, st.backoff = time.Time{}, firstBackoff
	k.mu.Unlock()
	if !had || prev.HubID != c.HubID || string(prev.Cert.Payload) != string(c.Cert.Payload) {
		k.notify()
	}
	k.Kick()
	return nil
}

// Forget drops the certificate for hubURL.
func (k *Keeper) Forget(_ context.Context, hubURL string) error {
	c, had := k.ring.CertFor(hubURL)
	if err := k.ring.Forget(hubURL); err != nil {
		return err
	}
	if had {
		k.mu.Lock()
		delete(k.state, c.HubID)
		k.mu.Unlock()
		k.notify()
	}
	return nil
}

// SignIn signs in to hubURL now, even if the user signed out of it before: they asked to.
func (k *Keeper) SignIn(ctx context.Context, hubURL string) (time.Time, error) {
	c, ok := k.ring.CertFor(hubURL)
	if !ok {
		return time.Time{}, ErrNoCert
	}
	exp, err := k.signIn(ctx, c)
	if err != nil && ctx.Err() == nil {
		k.failed(c, err)
	}
	return exp, err
}

// Has reports whether this device holds a certificate for hubURL.
func (k *Keeper) Has(hubURL string) bool {
	_, ok := k.ring.CertFor(hubURL)
	return ok
}

// Hubs lists the certified hubs and their sign-in state.
func (k *Keeper) Hubs() []HubView {
	out := []HubView{}
	for _, c := range k.ring.Certs() {
		v := HubView{HubID: c.HubID, URL: c.URL, SignedOut: k.store.SignedOut(c.URL)}
		v.Expires, v.SignedIn = k.store.Expires(c.URL)
		k.mu.Lock()
		if st := k.state[c.HubID]; st != nil {
			v.Error = st.err
		}
		k.mu.Unlock()
		out = append(out, v)
	}
	return out
}
