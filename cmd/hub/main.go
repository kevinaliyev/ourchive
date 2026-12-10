package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ourchive/ourchive/internal/audit"
	"github.com/ourchive/ourchive/internal/auth"
	"github.com/ourchive/ourchive/internal/clientdist"
	"github.com/ourchive/ourchive/internal/db"
	"github.com/ourchive/ourchive/internal/events"
	"github.com/ourchive/ourchive/internal/handoff"
	"github.com/ourchive/ourchive/internal/hubidentity"
	"github.com/ourchive/ourchive/internal/settings"
	"github.com/ourchive/ourchive/internal/shares"
	"github.com/ourchive/ourchive/internal/tunnel"
	"github.com/ourchive/ourchive/internal/vfs"
)

type healthResponse struct {
	Status  string `json:"status"`
	Version string `json:"version"`
	// APIVersion lets the desktop client detect a hub it does not understand.
	APIVersion int    `json:"api_version"`
	HubName    string `json:"hub_name"`
	// HubID and HubPubkey let the app pin this hub on first join and check it on every connection.
	HubID     string `json:"hub_id"`
	HubPubkey string `json:"hub_pubkey"`
	ShareHost string `json:"share_host"`
	// AgentHandshake is the newest tunnel handshake this hub accepts. 2: the signature goes in
	// headers and names the hub.
	AgentHandshake int `json:"agent_handshake"`
	// AgentControl is the host-health control-stream level (tunnel.AgentControl): 1 answers
	// refs_request, stores file_health and applies mount_action.
	AgentControl int    `json:"agent_control"`
	Time         string `json:"time"`
}

// hubApp holds the shared control-plane dependencies used across route modules.
type hubApp struct {
	store            *db.Store
	authSvc          *auth.Service
	broker           *tunnel.Broker
	tagStore         *vfs.TagStore
	settingsStore    *settings.Store
	auditSvc         *audit.Service
	eventBus         *events.Bus
	oidcMgr          *auth.OIDCManager
	passkeyMgr       *auth.PasskeyManager
	authLimiter      *ipRateLimiter
	shareSvc         *shares.Service
	clientHandoff    *handoff.Store
	clientDist       *clientdist.Resolver
	identitySvc      *hubidentity.Service
	thumbDir         string
	webDir           string
	distDir          string
	hubName          string
	publicHubURL     string
	agentDownloadURL string
	agentManifestURL string
	shareHost        string
	shareBaseURL     string
	// setupCode must accompany first-run setup, so whoever reaches a new hub first can't claim
	// it. It's printed in the hub's log (or set with OURCHIVE_SETUP_CODE). Empty in tests.
	setupCode string
}

func main() {
	addr := envOr("OURCHIVE_ADDR", ":8080")
	shareHost, shareBaseURL := resolveShareConfig(addr, os.Getenv("OURCHIVE_SHARE_HOST"), os.Getenv("OURCHIVE_SHARE_URL"))
	dbPath := envOr("OURCHIVE_DB_PATH", "data/ourchive.db")
	thumbDir := envOr("OURCHIVE_THUMB_DIR", "data/thumbs")
	webDir := envOr("OURCHIVE_WEB_DIR", "web/dist")
	distDir := envOr("OURCHIVE_DIST_DIR", "dist")
	publicHubURL := strings.TrimRight(envOr("OURCHIVE_PUBLIC_URL", "http://localhost"+addrPortSuffix(addr)), "/")
	hubName := strings.TrimSpace(os.Getenv("OURCHIVE_HUB_NAME"))
	if hubName == "" {
		if u, err := url.Parse(publicHubURL); err == nil && u.Hostname() != "" {
			hubName = u.Hostname()
		} else {
			hubName = "ourchive"
		}
	}
	agentDownloadURL := strings.TrimRight(os.Getenv("OURCHIVE_AGENT_DOWNLOAD_URL"), "/")
	agentManifestURL := strings.TrimSpace(os.Getenv("OURCHIVE_AGENT_MANIFEST_URL"))
	clientRepo := strings.TrimSpace(os.Getenv("OURCHIVE_CLIENT_RELEASE_REPO"))
	if clientRepo != "" && !clientdist.ValidRepo(clientRepo) {
		log.Printf("ignoring OURCHIVE_CLIENT_RELEASE_REPO=%q: expected owner/repo", clientRepo)
		clientRepo = ""
	}
	_ = os.MkdirAll(thumbDir, 0o755)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	store, err := db.OpenSQLite(ctx, dbPath)
	if err != nil {
		log.Fatalf("failed to open database: %v", err)
	}
	defer store.Close()

	authSvc := auth.NewService(store)
	hubKeyPath := envOr("OURCHIVE_HUB_KEY_PATH", filepath.Join(filepath.Dir(dbPath), "hub_identity.key"))
	hubKey, err := hubidentity.LoadOrCreateKey(hubKeyPath)
	if err != nil {
		log.Fatalf("failed to load hub identity key: %v", err)
	}
	identitySvc, err := hubidentity.New(store, authSvc, hubKey)
	if err != nil {
		log.Fatalf("failed to start hub identity: %v", err)
	}
	log.Printf("hub id %s (key %s)", identitySvc.HubID(), hubKeyPath)
	broker := tunnel.NewBroker(store)
	tagStore := vfs.NewTagStore(store)
	settingsStore := settings.NewStore(ctx, store)
	auditSvc := audit.NewService(store, settingsStore)
	eventBus := events.NewBus()
	oidcMgr := auth.NewOIDCManager(authSvc, settingsStore)
	passkeyMgr, err := auth.NewPasskeyManager(authSvc, publicHubURL)
	if err != nil {
		log.Printf("webauthn disabled: %v", err)
	}
	authLimiter := newIPRateLimiter(12, 12) // 12 req/min with burst 12 per IP on auth/invite/enroll endpoints

	// Push live node status / traffic heartbeats to SSE subscribers every 2.5s.
	go func() {
		t := time.NewTicker(2500 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if eventBus.Count() > 0 {
					eventBus.Publish("nodes.updated", map[string]any{"ts": time.Now().UTC().UnixMilli()})
				}
			}
		}
	}()

	shareSvc := shares.NewService(store, broker, settingsStore, shareBaseURL, thumbDir)
	shareSvc.SetAudit(auditSvc)

	hub := &hubApp{
		store:            store,
		authSvc:          authSvc,
		broker:           broker,
		tagStore:         tagStore,
		settingsStore:    settingsStore,
		auditSvc:         auditSvc,
		eventBus:         eventBus,
		oidcMgr:          oidcMgr,
		passkeyMgr:       passkeyMgr,
		authLimiter:      authLimiter,
		shareSvc:         shareSvc,
		thumbDir:         thumbDir,
		webDir:           webDir,
		distDir:          distDir,
		hubName:          hubName,
		publicHubURL:     publicHubURL,
		agentDownloadURL: agentDownloadURL,
		agentManifestURL: agentManifestURL,
		identitySvc:      identitySvc,
		clientDist:       clientdist.New(clientdist.Options{Repo: clientRepo, DistDir: distDir}),
		shareHost:        shareHost,
		shareBaseURL:     shareBaseURL,
	}

	if n, err := authSvc.UserCount(ctx); err == nil && n == 0 {
		hub.setupCode = strings.TrimSpace(os.Getenv("OURCHIVE_SETUP_CODE"))
		if hub.setupCode == "" {
			hub.setupCode = newSetupCode()
		}
		log.Printf("first-run setup: this hub has no accounts yet. Create the Host Admin at %s with setup code %s", publicHubURL, hub.setupCode)
	}

	appMux := http.NewServeMux()
	hub.registerSystemRoutes(appMux)
	hub.registerAuthRoutes(appMux)
	hub.registerNodeRoutes(appMux)
	hub.registerVFSRoutes(appMux)
	hub.registerShareRoutes(appMux)
	hub.registerComputeRoutes(appMux)
	hub.registerClientRoutes(appMux)
	hub.registerIdentityRoutes(appMux)

	// --- Single-Process Production Web UI Serving (OURCHIVE_WEB_DIR, default: web/dist) ---
	if info, err := os.Stat(filepath.Join(webDir, "index.html")); err == nil && !info.IsDir() {
		log.Printf("serving built Web UI from %s", webDir)
		appMux.HandleFunc("/", newSPAHandler(webDir))
	}

	// --- Isolated Share Subdomain (s.localhost / s.yourdomain.com) ---
	shareHandler := shareSvc.ShareHandler()

	if u, err := url.Parse(publicHubURL); err == nil && strings.EqualFold(u.Hostname(), shareHost) {
		log.Printf("warning: OURCHIVE_SHARE_HOST (%s) matches OURCHIVE_PUBLIC_URL host; use a separate subdomain (e.g. s.%s) for isolated share links", shareHost, shareHost)
	}

	rootHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setBaselineHeaders(w, r)

		host := strings.ToLower(strings.Split(r.Host, ":")[0])
		if host == shareHost {
			shareHandler.ServeHTTP(w, r)
			return
		}
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")

		if blockedCrossOrigin(r) {
			writeError(w, http.StatusForbidden, "cross-site request blocked")
			return
		}

		appMux.ServeHTTP(w, r)
	})

	srv := &http.Server{
		Addr:              addr,
		Handler:           rootHandler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Printf("ourchive hub listening on http://localhost%s (share host: %s, db: %s)", addr, shareHost, dbPath)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("hub server error: %v", err)
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	log.Println("ourchive hub stopped")
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func newSPAHandler(webDir string) http.HandlerFunc {
	absRoot, _ := filepath.Abs(webDir)
	indexPath := filepath.Join(absRoot, "index.html")
	fsHandler := http.FileServer(http.Dir(absRoot))

	return func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeError(w, http.StatusNotFound, "not found")
			return
		}
		clean := filepath.Clean(strings.TrimPrefix(r.URL.Path, "/"))
		if clean == "." || clean == "" {
			w.Header().Set("Cache-Control", "no-cache")
			http.ServeFile(w, r, indexPath)
			return
		}
		target := filepath.Join(absRoot, clean)
		if strings.HasPrefix(target, absRoot+string(os.PathSeparator)) {
			if info, err := os.Stat(target); err == nil && !info.IsDir() {
				if strings.HasPrefix(r.URL.Path, "/assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				fsHandler.ServeHTTP(w, r)
				return
			}
		}
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFile(w, r, indexPath)
	}
}

type ipBucket struct {
	tokens float64
	last   time.Time
}

type ipRateLimiter struct {
	mu          sync.Mutex
	buckets     map[string]*ipBucket
	ratePerSec  float64
	burst       float64
	lastCleanup time.Time
}

func newIPRateLimiter(perMinute, burst int) *ipRateLimiter {
	return &ipRateLimiter{
		buckets:     map[string]*ipBucket{},
		ratePerSec:  float64(perMinute) / 60.0,
		burst:       float64(burst),
		lastCleanup: time.Now(),
	}
}

func (l *ipRateLimiter) Allow(ip string) bool {
	if ip == "" {
		ip = "unknown"
	}
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.lastCleanup) > 10*time.Minute {
		for k, b := range l.buckets {
			if now.Sub(b.last) > 15*time.Minute {
				delete(l.buckets, k)
			}
		}
		l.lastCleanup = now
	}
	b, ok := l.buckets[ip]
	if !ok {
		l.buckets[ip] = &ipBucket{tokens: l.burst - 1, last: now}
		return true
	}
	b.tokens += now.Sub(b.last).Seconds() * l.ratePerSec
	if b.tokens > l.burst {
		b.tokens = l.burst
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens -= 1
	return true
}

func copyThrottled(w io.Writer, r io.Reader, capBytesPerSec int64) {
	buf := make([]byte, 32*1024)
	start := time.Now()
	var total int64
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			total += int64(n)
			expected := time.Duration(float64(total) / float64(capBytesPerSec) * float64(time.Second))
			if wait := expected - time.Since(start); wait > 0 {
				time.Sleep(wait)
			}
		}
		if err != nil {
			return
		}
	}
}

// setBaselineHeaders sets the security headers every response gets. HSTS is only sent on
// requests that arrived over https (directly, or through a proxy such as Caddy that says so in
// X-Forwarded-Proto), so local http development keeps working.
func setBaselineHeaders(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
	}
}

// blockedCrossOrigin is the hub's CSRF check: a browser may change things through /api only
// from the hub's own pages. Requests a browser marks as coming from another site, or from another
// origin on the same site (a sibling subdomain such as the share host, which session cookies
// still reach), are refused. Requests without fetch metadata (the agent, the desktop app's proxy,
// scripts) aren't browser cross-origin requests and pass.
func blockedCrossOrigin(r *http.Request) bool {
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		return false
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	switch strings.ToLower(r.Header.Get("Sec-Fetch-Site")) {
	case "", "same-origin", "none":
		return false
	}
	return true
}

// newSetupCode makes a short code for first-run setup: 10 characters from an alphabet without
// look-alikes, about 50 bits.
func newSetupCode() string {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	b := make([]byte, 10)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	out := make([]byte, 0, 11)
	for i, c := range b {
		if i == 5 {
			out = append(out, '-')
		}
		out = append(out, alphabet[int(c)%len(alphabet)])
	}
	return string(out)
}

// setupCodeOK compares a submitted first-run setup code with the hub's, ignoring case, spaces
// and dashes.
func setupCodeOK(want, got string) bool {
	norm := func(s string) string {
		return strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(s)))
	}
	return subtle.ConstantTimeCompare([]byte(norm(want)), []byte(norm(got))) == 1
}

// writeSessionError answers a failed sign-in at the point a session is created: a disabled
// member gets a clear 403, anything else a 500.
func writeSessionError(w http.ResponseWriter, err error) {
	if errors.Is(err, auth.ErrAccountDisabled) {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	writeError(w, http.StatusInternalServerError, "failed to create session")
}

func sessionErrorText(err error) string {
	if errors.Is(err, auth.ErrAccountDisabled) {
		return err.Error()
	}
	return "failed to create session"
}

// addrPortSuffix extracts ":port" from a listen address such as ":8080" or "127.0.0.1:8080".
func addrPortSuffix(addr string) string {
	addr = strings.TrimSpace(addr)
	if _, port, err := net.SplitHostPort(addr); err == nil && port != "" {
		return ":" + port
	}
	if strings.HasPrefix(addr, ":") {
		return addr
	}
	return ""
}

// resolveShareConfig normalizes OURCHIVE_SHARE_HOST and OURCHIVE_SHARE_URL and derives either
// value from the other when only one is configured.
func resolveShareConfig(addr, envHost, envURL string) (shareHost, shareBaseURL string) {
	rawHost := strings.TrimSpace(envHost)
	if rawHost != "" {
		if strings.Contains(rawHost, "://") {
			if u, err := url.Parse(rawHost); err == nil && u.Hostname() != "" {
				shareHost = strings.ToLower(u.Hostname())
			}
		} else {
			h := strings.TrimRight(rawHost, "/")
			if hostOnly, _, err := net.SplitHostPort(h); err == nil && hostOnly != "" {
				h = hostOnly
			} else if i := strings.IndexByte(h, '/'); i >= 0 {
				h = h[:i]
			}
			shareHost = strings.ToLower(strings.TrimSpace(h))
		}
	}

	rawURL := strings.TrimRight(strings.TrimSpace(envURL), "/")
	if rawURL != "" {
		if u, err := url.Parse(rawURL); err == nil && u.Hostname() != "" && (u.Scheme == "http" || u.Scheme == "https") {
			shareBaseURL = rawURL
			if shareHost == "" {
				shareHost = strings.ToLower(u.Hostname())
			}
		}
	}

	if shareHost == "" {
		shareHost = "s.localhost"
	}

	if shareBaseURL == "" {
		if rawHost != "" && shareHost != "localhost" && !strings.HasSuffix(shareHost, ".localhost") {
			shareBaseURL = "https://" + shareHost
		} else {
			shareBaseURL = "http://" + shareHost + addrPortSuffix(addr)
		}
	}
	return shareHost, shareBaseURL
}
