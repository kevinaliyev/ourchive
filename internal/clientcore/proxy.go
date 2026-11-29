package clientcore

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"path/filepath"
	"time"
)

// SessionsPath is where hub sessions are kept beside the app's state file: sessions.json in the
// same folder. It is "" (in memory) for an in-memory state. The background service uses the same
// file.
func SessionsPath(statePath string) string {
	if statePath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(statePath), "sessions.json")
}

// serveProxy forwards the bundled UI's /api and /downloads calls to the active hub, with that
// hub's session attached by whoever keeps the sessions (the background service, or this
// process). Middleware has already checked the origin and adjusted the request for the webview.
func (c *Core) serveProxy(w http.ResponseWriter, r *http.Request) {
	hub, ok := c.hubs.Active()
	if !ok {
		writeJSONError(w, http.StatusServiceUnavailable, "no hub selected")
		return
	}
	c.sessions.Proxy(w, r, hub.URL)
}

// hubUnreachable is the proxy's report that a hub didn't answer.
func (c *Core) hubUnreachable(hubURL string, err error) {
	if hub, ok := c.hubs.FindByURL(hubURL); ok {
		c.recordUnreachable(hub, err)
	}
}

// moveLegacySessions hands the sessions older versions kept in state.json to the session store,
// then removes them from state.json. If the store can't take them now, they stay for the next
// start.
func (c *Core) moveLegacySessions() {
	legacy := c.hubs.legacySessions()
	if len(legacy) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
	defer cancel()
	if err := c.sessions.Import(ctx, legacy); err != nil {
		log.Printf("moving saved hub sessions out of state.json: %v (kept for the next start)", err)
		return
	}
	if err := c.hubs.dropLegacySessions(); err != nil {
		log.Printf("removing moved sessions from state.json: %v", err)
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
