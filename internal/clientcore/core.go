// Package clientcore is the desktop client's native backend, independent of any GUI toolkit.
//
// The client's window shows the same React UI the hub serves, bundled into the app. Core sits in
// front of those assets as an http.Handler and gives the bundled UI what being served by a hub
// used to give it for free:
//
//   - /api/* and /downloads/* are reverse-proxied to the active hub with that hub's session
//     attached, so the UI's relative fetch("/api/…") calls work unchanged and the webview never
//     holds hub cookies. Sessions and the proxy live in the background service when it runs
//     (internal/hubsession), and in this process otherwise.
//   - /_client/* is a small JSON bridge for things only the app can do: switch hubs, sign in
//     through the system browser, save downloads with a native dialog, and drive the embedded
//     contributor agent. The UI follows state changes by long-polling /_client/state.
//
// The GUI shell (cmd/client, Wails today) supplies a Shell for native dialogs, links and
// notifications, and forwards ourchive:// deep links to HandleDeepLink.
package clientcore

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"io"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ourchive/ourchive/internal/agentstatus"
	"github.com/ourchive/ourchive/internal/clientidentity"
	"github.com/ourchive/ourchive/internal/devicekeys"
	"github.com/ourchive/ourchive/internal/hubsession"
	"github.com/ourchive/ourchive/internal/identity"
	"github.com/ourchive/ourchive/internal/prefs"
)

// APIVersion is the hub API version this client understands (see /api/health api_version).
// 3: website sign-in with the app (POST /api/auth/web-handoff, GET /auth/app).
const APIVersion = 3

// Shell is implemented by the native host.
type Shell interface {
	// OpenExternal opens an http(s) URL in the user's default browser.
	OpenExternal(url string) error
	// SaveFileDialog asks where to save a file. An empty path and nil error mean "cancelled".
	SaveFileDialog(suggestedName string) (string, error)
	// Notify shows a desktop notification. Failures are ignored.
	Notify(title, body string)
	// ShowWindow brings the main window to the front.
	ShowWindow()
}

// Agent is the part of the contributor agent the client drives. It is satisfied by
// *agentcore.Runner and is nil on platforms where contributing is unsupported.
type Agent interface {
	Status() []agentstatus.HubStatus
	Subscribe() (<-chan []agentstatus.HubStatus, func())
	Retry(hubURL string) bool
	AddHub(configPath string) error
	ForgetHub(hubURL string) error
}

// EnrollRequest is what the client needs to enroll this machine with a hub.
type EnrollRequest struct {
	HubURL   string
	Token    string
	Name     string
	ReadOnly bool
}

// EnrollFunc enrolls this machine and returns the written agent config path.
type EnrollFunc func(ctx context.Context, req EnrollRequest) (configPath string, err error)

// CertifyHostFunc issues a host-only certificate for a machine's own key on one hub.
type CertifyHostFunc func(ctx context.Context, hubID string, pub ed25519.PublicKey, name string) (identity.Signed, error)

// LinkHostFunc moves this computer's connection to hubURL onto key sign-in with certify
// (agentcore.LinkHost). linked is false when there was nothing to do.
type LinkHostFunc func(ctx context.Context, hubURL string, certify CertifyHostFunc) (linked bool, err error)

// PlatformInfo tells the UI what this build can do.
type PlatformInfo struct {
	OS          string `json:"os"`
	Mobile      bool   `json:"mobile"`
	Contributor bool   `json:"contributor"`
	// ContributorNote explains why contributing is unavailable, when it is.
	ContributorNote string `json:"contributor_note,omitempty"`
	// ServiceStuck means the app's own background service holds this computer's sharing but
	// doesn't answer; the UI offers to try again or to stop it (StuckService).
	ServiceStuck bool `json:"service_stuck,omitempty"`
	// CLIAgent says what the command-line agent (`ourchive-agent`) does on this computer that the
	// app can take over (CLIAgent.TakeOverFromCLI): it starts at login, or holds the sharing.
	CLIAgent string `json:"cli_agent,omitempty"`
	// Hostname is the name enrollment uses when the user leaves the machine name empty.
	Hostname string `json:"hostname,omitempty"`
}

// Options configures New.
type Options struct {
	// StatePath is where saved hubs are persisted. Empty keeps them in memory.
	StatePath string
	// Sessions holds the hub sessions and proxies /api calls with them: the background service's
	// (hubsession.Remote). Nil keeps them in this process, in SessionsPath(StatePath).
	Sessions hubsession.Sessions
	// Device holds this install's device keys and signs in with them: the background service's
	// (devicekeys.Remote), given together with its Sessions. Nil keeps them in this process, in
	// IdentityDir, with a keeper beside the local sessions.
	Device devicekeys.Keys
	// Version is the client's version string, shown in the UI.
	Version string
	Shell   Shell
	// Agent and Enroll are nil when this build cannot contribute storage (e.g. iOS).
	Agent  Agent
	Enroll EnrollFunc
	// LinkHost, when set, moves this computer's token-enrolled connections onto key sign-in once
	// the identity is unlocked (design phase 5, "migrating token-enrolled hosts").
	LinkHost LinkHostFunc
	// ApproveFolder, when set, approves a local folder or file for sharing with hubURL on this
	// computer (agentcore.ApproveFolder). Hubs can only ask; this computer decides.
	ApproveFolder func(hubURL, path string) error
	// Mobile marks iOS/Android builds.
	Mobile bool
	// ContributorNote is shown when Agent is nil, e.g. "another agent is already running".
	ContributorNote string
	// CLIAgent, when set, lets the app take over from the command-line agent on this computer.
	CLIAgent CLIAgent
	// HTTPClient is used for direct calls to hubs (health, sign-in exchange, downloads).
	HTTPClient *http.Client
	// Transport is used by the API proxy when Sessions is nil. Nil means a clone of
	// http.DefaultTransport.
	Transport http.RoundTripper
	// IdentityDir holds this device's identity (identity.ourchive, device.secret, unlock.key).
	// Empty turns identities off.
	IdentityDir string
	// PreferencesPath is preferences.toml. Empty keeps the defaults and writes nothing.
	PreferencesPath string
	// DeviceName labels this device in certificates; empty uses the host name.
	DeviceName string
	// IdentityKDF overrides the identity file's Argon2id parameters. Tests only.
	IdentityKDF *identity.KDFParams
}

// Core is the client backend. Create it with New and mount Handler in front of the UI assets.
type Core struct {
	opts     Options
	hubs     *HubStore
	sessions hubsession.Sessions
	shell    Shell
	http     *http.Client

	// linking is set while linkHostsAsync runs, so unlock and enroll don't link twice at once.
	linking atomic.Bool

	mu          sync.Mutex
	hubInfo     map[string]HubInfo
	signIns     map[string]pendingSignIn
	signInState *SignInStatus
	enrollment  *pendingEnrollment
	suggestion  *hubSuggestion
	webSignIn   *pendingWebSignIn
	downloads   []*Download

	ident          *clientidentity.Manager
	device         devicekeys.Keys
	keeper         *devicekeys.Keeper // set when this process keeps hubs signed in itself
	prefs          *prefs.Store
	joining        *pendingJoin
	identityNotice string
	nextDLID       int

	subsMu  sync.Mutex
	subs    map[int]chan struct{}
	nextID  int
	version atomic.Uint64

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// HubInfo is what the client last learned from a hub's /api/health.
type HubInfo struct {
	Reachable  bool      `json:"reachable"`
	Name       string    `json:"name,omitempty"`
	Version    string    `json:"version,omitempty"`
	APIVersion int       `json:"api_version"`
	Compatible bool      `json:"compatible"`
	Error      string    `json:"error,omitempty"`
	CheckedAt  time.Time `json:"checked_at"`
}

// HubView is a saved hub as the UI sees it.
type HubView struct {
	Hub
	Active   bool     `json:"active"`
	SignedIn bool     `json:"signed_in"`
	Info     *HubInfo `json:"info,omitempty"`
	// IdentityLinked reports whether this device's identity is on this hub.
	IdentityLinked bool `json:"identity_linked"`
	// KeySignIn reports whether this device can sign in to the hub with its key by itself,
	// without unlocking the identity (it holds a certificate for it).
	KeySignIn bool `json:"key_sign_in"`
}

// SignInStatus reports the outcome of the most recent browser sign-in.
type SignInStatus struct {
	HubID   string    `json:"hub_id"`
	Pending bool      `json:"pending"`
	Error   string    `json:"error,omitempty"`
	At      time.Time `json:"at"`
}

// PendingEnrollmentView is an ourchive://enroll link waiting for the user to confirm.
type PendingEnrollmentView struct {
	HubURL     string    `json:"hub_url"`
	HubSaved   bool      `json:"hub_saved"`
	ReceivedAt time.Time `json:"received_at"`
}

// State is everything the UI and tray render.
type State struct {
	// Version increases on every change; pass it back as ?since= to wait for the next one.
	Version           uint64                  `json:"version"`
	ClientVersion     string                  `json:"client_version"`
	APIVersion        int                     `json:"api_version"`
	Platform          PlatformInfo            `json:"platform"`
	Hubs              []HubView               `json:"hubs"`
	ActiveHubID       string                  `json:"active_hub_id,omitempty"`
	Agent             []agentstatus.HubStatus `json:"agent"`
	AgentSummary      agentstatus.Summary     `json:"agent_summary"`
	SignIn            *SignInStatus           `json:"sign_in,omitempty"`
	PendingEnrollment *PendingEnrollmentView  `json:"pending_enrollment,omitempty"`
	// SuggestedHub is an address from the website's "Open Ourchive app" button for Add hub.
	SuggestedHub *SuggestedHubView `json:"suggested_hub,omitempty"`
	// PendingWebSignIn is the website's "Sign in with the Ourchive app" request, waiting for a click.
	PendingWebSignIn *PendingWebSignInView `json:"pending_web_sign_in,omitempty"`
	Downloads        []Download            `json:"downloads"`
	// Identity is nil when this build has identities turned off.
	Identity    *IdentityView    `json:"identity,omitempty"`
	PendingJoin *PendingJoinView `json:"pending_join,omitempty"`
}

// New opens the hub store and starts background work (agent status relay, hub health checks).
func New(opts Options) (*Core, error) {
	if opts.Shell == nil {
		return nil, errors.New("clientcore: Shell is required")
	}
	hubs, err := OpenHubStore(opts.StatePath)
	if err != nil {
		return nil, err
	}
	sessions := opts.Sessions
	if sessions == nil {
		store, err := hubsession.Open(SessionsPath(opts.StatePath))
		if err != nil {
			return nil, err
		}
		sessions = hubsession.NewLocal(store, hubsession.ProxyOptions{Transport: opts.Transport, ClientVersion: opts.Version})
	}
	if opts.IdentityDir != "" && opts.Device == nil {
		if _, local := sessions.(*hubsession.Local); !local {
			return nil, errors.New("clientcore: Device is required with sessions kept elsewhere")
		}
	}
	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := &Core{
		opts:     opts,
		hubs:     hubs,
		sessions: sessions,
		shell:    opts.Shell,
		http:     httpClient,
		hubInfo:  map[string]HubInfo{},
		signIns:  map[string]pendingSignIn{},
		subs:     map[int]chan struct{}{},
		ctx:      ctx,
		cancel:   cancel,
	}
	hooks := hubsession.Hooks{Changed: c.changed, Unreachable: c.hubUnreachable}
	if opts.IdentityDir != "" {
		c.device = opts.Device
		if c.device == nil {
			// No service holds the device keys: keep hubs signed in from this process.
			ring, err := devicekeys.Open(devicekeys.Options{Dir: opts.IdentityDir, HTTP: httpClient})
			if err != nil {
				cancel()
				return nil, err
			}
			c.keeper = devicekeys.NewKeeper(ring, sessions.(*hubsession.Local).Store())
			c.keeper.Watch(c.changed)
			hooks.Unauthorized = c.keeper.Unauthorized
			c.device = c.keeper
		}
	}
	sessions.SetHooks(hooks)
	c.moveLegacySessions()
	if err := c.initIdentity(); err != nil {
		cancel()
		return nil, err
	}
	if c.keeper != nil {
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			c.keeper.Run(ctx)
		}()
	}

	if opts.Agent != nil {
		updates, unsubscribe := opts.Agent.Subscribe()
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			defer unsubscribe()
			for {
				select {
				case <-ctx.Done():
					return
				case _, ok := <-updates:
					if !ok {
						return
					}
					c.changed()
				}
			}
		}()
	}
	if h, ok := hubs.Active(); ok {
		c.probeHubAsync(h)
	}
	return c, nil
}

// Close stops background work. In-flight downloads are cancelled.
func (c *Core) Close() {
	c.cancel()
	c.wg.Wait()
}

// Handler serves the bridge and the API proxy, and passes everything else to assets.
func (c *Core) Handler(assets http.Handler) http.Handler { return c.Middleware(assets) }

// Middleware is Handler in the shape GUI asset servers expect.
func (c *Core) Middleware(next http.Handler) http.Handler {
	bridge := c.bridgeMux()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/_client/"):
			if !sameOriginRequest(r) {
				writeJSONError(w, http.StatusForbidden, "cross-origin request blocked")
				return
			}
			bridge.ServeHTTP(w, r)
		case strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/downloads/"):
			if !sameOriginRequest(r) {
				writeJSONError(w, http.StatusForbidden, "cross-origin request blocked")
				return
			}
			if wantsEventStream(r) && !canStream(w) {
				// Some webviews (WebView2 under Wails) deliver a response only once the handler
				// returns, so an endless event stream would just pile up in memory. Refuse it; the
				// UI already falls back to polling when its EventSource fails.
				writeJSONError(w, http.StatusNotImplemented, "live event streams are not supported in this webview")
				return
			}
			if !canStream(w) {
				capOpenRange(r, bufferedRangeCap)
			}
			restoreBodyLength(r)
			c.serveProxy(w, r)
		default:
			next.ServeHTTP(w, r)
		}
	})
}

// sameOriginRequest rejects requests a browser engine marks as coming from another origin. Pages
// the app shows are all same-origin; anything else (for example an HTML file opened from a hub,
// which the hub serves with a sandbox CSP and so runs in an opaque origin) must not be able to use
// the injected hub session or the bridge. Requests without fetch metadata are allowed: not every
// webview sends it for custom schemes.
func sameOriginRequest(r *http.Request) bool {
	switch strings.ToLower(r.Header.Get("Sec-Fetch-Site")) {
	case "", "same-origin", "none":
		return true
	default:
		return false
	}
}

// restoreBodyLength undoes a quirk of WebView2: it gives the app request bodies without a
// Content-Length, so the request arrives with ContentLength 0 and a body attached. The reverse proxy
// reads 0 as "no body" and would drop it (the hub then answers "invalid JSON body"). A body that
// turns out to have data is marked as unknown-length so it is forwarded chunked, without buffering
// uploads; one that is really empty becomes http.NoBody.
func restoreBodyLength(r *http.Request) {
	if r.ContentLength != 0 || r.Body == nil || r.Body == http.NoBody {
		return
	}
	var first [1]byte
	n, err := io.ReadFull(r.Body, first[:])
	if n == 0 {
		if err == io.EOF {
			_ = r.Body.Close()
			r.Body = http.NoBody
		}
		return
	}
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(first[:n]), r.Body), r.Body}
	r.ContentLength = -1
	r.Header.Del("Content-Length")
}

// bufferedRangeCap is the largest byte range requested from a hub on behalf of a webview that
// buffers whole responses. Media elements ask for "bytes=N-" and happily continue with the next
// range after a 206, so capping keeps a video preview from being pulled into memory in one piece.
const bufferedRangeCap = 8 << 20

// capOpenRange rewrites an open-ended single range ("bytes=N-") to at most max bytes.
func capOpenRange(r *http.Request, max int64) {
	spec := strings.TrimSpace(r.Header.Get("Range"))
	if !strings.HasPrefix(spec, "bytes=") || !strings.HasSuffix(spec, "-") || strings.Contains(spec, ",") {
		return
	}
	start, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(spec, "bytes="), "-"), 10, 64)
	if err != nil || start < 0 {
		return
	}
	r.Header.Set("Range", "bytes="+strconv.FormatInt(start, 10)+"-"+strconv.FormatInt(start+max-1, 10))
}

func wantsEventStream(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "text/event-stream")
}

// canStream reports whether bytes written to w reach the page before the handler returns.
func canStream(w http.ResponseWriter) bool {
	_, ok := w.(http.Flusher)
	return ok
}

// WaitForChange blocks until the state version exceeds since, ctx ends, or timeout passes, and
// returns the current State either way. It is how the UI follows state on every platform,
// including webviews that cannot stream responses.
func (c *Core) WaitForChange(ctx context.Context, since uint64, timeout time.Duration) State {
	updates, unsubscribe := c.Subscribe()
	defer unsubscribe()
	if c.version.Load() > since {
		return c.Snapshot()
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return c.Snapshot()
		case <-c.ctx.Done():
			return c.Snapshot()
		case <-timer.C:
			return c.Snapshot()
		case <-updates:
			if c.version.Load() > since {
				return c.Snapshot()
			}
		}
	}
}

// Snapshot returns the current State.
func (c *Core) Snapshot() State {
	active, _ := c.hubs.Active()
	st := State{
		Version:       c.version.Load(),
		ClientVersion: c.opts.Version,
		APIVersion:    APIVersion,
		Platform: PlatformInfo{
			OS:              runtime.GOOS,
			Mobile:          c.opts.Mobile,
			Contributor:     c.opts.Agent != nil && c.opts.Enroll != nil,
			ContributorNote: c.opts.ContributorNote,
			Hostname:        hostname(),
		},
		ActiveHubID: active.ID,
		Agent:       []agentstatus.HubStatus{},
		Downloads:   []Download{},
	}
	for _, h := range c.hubs.List() {
		v := HubView{Hub: h, Active: h.ID == active.ID, SignedIn: c.sessions.SignedIn(h.URL)}
		if c.device != nil {
			v.KeySignIn = c.device.Has(h.URL)
		}
		if c.ident != nil {
			if c.ident.Unlocked() {
				_, v.IdentityLinked = c.ident.MembershipByURL(h.URL)
			} else {
				v.IdentityLinked = h.Identity
			}
		}
		c.mu.Lock()
		if info, ok := c.hubInfo[h.ID]; ok {
			info := info
			v.Info = &info
		}
		c.mu.Unlock()
		st.Hubs = append(st.Hubs, v)
	}
	if st.Hubs == nil {
		st.Hubs = []HubView{}
	}
	if c.opts.Agent != nil {
		if s := c.opts.Agent.Status(); s != nil {
			st.Agent = s
		}
	}
	if problem := c.serviceProblem(); problem != "" {
		st.Platform.Contributor, st.Platform.ContributorNote, st.Platform.ServiceStuck = false, problem, true
	}
	if c.opts.CLIAgent != nil {
		st.Platform.CLIAgent = c.opts.CLIAgent.CLIAgentNote()
	}
	st.AgentSummary = agentstatus.Summarize(st.Agent)
	st.Identity = c.identityView()
	st.PendingJoin = c.pendingJoinView()

	c.mu.Lock()
	if c.signInState != nil {
		s := *c.signInState
		st.SignIn = &s
	}
	if c.enrollment != nil && !c.enrollment.expired(time.Now()) {
		_, saved := c.hubs.FindByURL(c.enrollment.HubURL)
		st.PendingEnrollment = &PendingEnrollmentView{HubURL: c.enrollment.HubURL, HubSaved: saved, ReceivedAt: c.enrollment.ReceivedAt}
	}
	st.SuggestedHub = c.suggestionViewLocked(time.Now())
	st.PendingWebSignIn = c.webSignInViewLocked(time.Now())
	for _, d := range c.downloads {
		st.Downloads = append(st.Downloads, *d)
	}
	c.mu.Unlock()
	return st
}

// Subscribe returns a channel that receives a signal after every state change (coalesced), plus
// an unsubscribe function. Call Snapshot to read the new state.
func (c *Core) Subscribe() (<-chan struct{}, func()) {
	c.subsMu.Lock()
	defer c.subsMu.Unlock()
	id := c.nextID
	c.nextID++
	ch := make(chan struct{}, 1)
	c.subs[id] = ch
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			c.subsMu.Lock()
			defer c.subsMu.Unlock()
			delete(c.subs, id)
			close(ch)
		})
	}
}

func (c *Core) changed() {
	c.version.Add(1)
	c.subsMu.Lock()
	defer c.subsMu.Unlock()
	for _, ch := range c.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// hostname is os.Hostname, or "" when it can't be read.
func hostname() string {
	h, _ := os.Hostname()
	return h
}
