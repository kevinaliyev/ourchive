package clientcore

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ourchive/ourchive/internal/hubaddr"
)

// bridgeHeader must be present on every mutating bridge call. A custom header cannot be sent
// cross-origin without a CORS preflight, which the bridge never grants.
const bridgeHeader = "X-Ourchive-Client"

// longPollTimeout bounds GET /_client/state?since=… so idle connections are recycled.
const longPollTimeout = 25 * time.Second

func (c *Core) bridgeMux() http.Handler {
	mux := http.NewServeMux()
	c.hostHealthRoutes(mux)
	c.localAgentRoutes(mux)
	// GET /_client/state returns the state at once. With ?since=<version> it long-polls: it waits
	// (up to 25s) for a newer version. Long-polling rather than server-sent events, because not
	// every webview can stream a response (WebView2 under Wails buffers until the handler returns).
	mux.HandleFunc("GET /_client/state", func(w http.ResponseWriter, r *http.Request) {
		since := r.URL.Query().Get("since")
		if since == "" {
			writeJSON(w, http.StatusOK, c.Snapshot())
			return
		}
		n, err := strconv.ParseUint(since, 10, 64)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "since must be a state version")
			return
		}
		writeJSON(w, http.StatusOK, c.WaitForChange(r.Context(), n, longPollTimeout))
	})

	mux.HandleFunc("POST /_client/hubs", c.mutating(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			URL      string `json:"url"`
			Name     string `json:"name"`
			Activate bool   `json:"activate"`
			Force    bool   `json:"force"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		norm, err := hubaddr.Normalize(req.URL)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		info := c.probeHub(Hub{ID: hubID(norm), URL: norm, Name: defaultHubName(norm)})
		if !info.Reachable && !req.Force {
			msg := "could not verify " + norm + ": " + info.Error
			if strings.HasPrefix(norm, "https://") && strings.Contains(info.Error, "server gave HTTP response to HTTPS client") {
				msg = norm + " answers over plain http, not https. Hubs must use https; only a hub on this computer may use plain http."
			}
			writeJSONError(w, http.StatusBadRequest, msg)
			return
		}
		name := req.Name
		if strings.TrimSpace(name) == "" {
			name = info.Name
		}
		hub, err := c.hubs.Add(name, norm)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if req.Activate {
			_ = c.hubs.SetActive(hub.ID)
		}
		c.clearSuggestion(norm)
		c.changed()
		// After a restore from the phrase the identity doesn't know its hubs; adding one back
		// finds the account there and signs in with the key.
		c.recognizeAsync(hub)
		writeJSON(w, http.StatusCreated, hub)
	}))

	// Dismisses the address the website's "Open Ourchive app" button suggested for Add hub.
	mux.HandleFunc("DELETE /_client/hub-suggestion", c.mutating(func(w http.ResponseWriter, r *http.Request) {
		if c.clearSuggestion("") {
			c.changed()
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))

	mux.HandleFunc("DELETE /_client/hubs/{id}", c.mutating(func(w http.ResponseWriter, r *http.Request) {
		hub, ok := c.hubs.Get(r.PathValue("id"))
		if !ok {
			writeJSONError(w, http.StatusNotFound, ErrUnknownHub.Error())
			return
		}
		if err := c.hubs.Remove(hub.ID); err != nil {
			writeJSONError(w, statusFor(err), err.Error())
			return
		}
		// Forget the session and the device certificate too, so re-adding the hub starts signed
		// out and nothing signs in to a hub the app no longer lists.
		if err := c.sessions.Clear(r.Context(), hub.URL); err != nil {
			log.Printf("forgetting the session for %s: %v", hub.URL, err)
		}
		if c.device != nil {
			if err := c.device.Forget(r.Context(), hub.URL); err != nil {
				log.Printf("forgetting this device's certificate for %s: %v", hub.URL, err)
			}
		}
		c.changed()
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))

	mux.HandleFunc("POST /_client/hubs/{id}/activate", c.mutating(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := c.hubs.SetActive(id); err != nil {
			writeJSONError(w, statusFor(err), err.Error())
			return
		}
		if hub, ok := c.hubs.Get(id); ok {
			c.probeHubAsync(hub)
			// The device keys sign in if the hub needs it (and the user didn't sign out of it).
			if !c.sessions.SignedIn(hub.URL) && c.ident != nil && c.ident.Unlocked() {
				if _, member := c.ident.MembershipByURL(hub.URL); member {
					c.certifyAsync(hub)
				}
			}
		}
		c.changed()
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))

	mux.HandleFunc("POST /_client/hubs/{id}/sign-in", c.mutating(func(w http.ResponseWriter, r *http.Request) {
		if err := c.BeginBrowserSignIn(r.PathValue("id")); err != nil {
			writeJSONError(w, statusFor(err), err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))

	// "Open in your browser": sign the default browser in to this hub with the identity.
	mux.HandleFunc("POST /_client/hubs/{id}/open-in-browser", c.mutating(func(w http.ResponseWriter, r *http.Request) {
		if err := c.OpenInBrowser(r.Context(), r.PathValue("id")); err != nil {
			writeJSONError(w, webSignInStatus(err), err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))

	// The answer to the website's "Sign in with the Ourchive app" (ourchive://signin).
	mux.HandleFunc("POST /_client/web-sign-in", c.mutating(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Accept bool `json:"accept"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		if err := c.answerWebSignIn(r.Context(), req.Accept); err != nil {
			writeJSONError(w, webSignInStatus(err), err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))

	mux.HandleFunc("POST /_client/open-external", c.mutating(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			URL string `json:"url"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		u, err := url.Parse(strings.TrimSpace(req.URL))
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			writeJSONError(w, http.StatusBadRequest, "only http(s) links can be opened")
			return
		}
		if err := c.shell.OpenExternal(u.String()); err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))

	mux.HandleFunc("POST /_client/download", c.mutating(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Path     string `json:"path"`
			Filename string `json:"filename"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		d, err := c.StartDownload(req.Path, req.Filename)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"started": d != nil, "download": d})
	}))

	mux.HandleFunc("POST /_client/save-blob", c.mutating(func(w http.ResponseWriter, r *http.Request) {
		path, err := c.SaveBlob(r.Context(), r.URL.Query().Get("filename"), r.Body)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if path != "" {
			c.shell.Notify("Saved", path)
		}
		writeJSON(w, http.StatusOK, map[string]any{"saved": path != "", "path": path})
	}))

	mux.HandleFunc("POST /_client/agent/retry", c.mutating(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			HubURL string `json:"hub_url"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": c.RetryAgent(req.HubURL)})
	}))

	mux.HandleFunc("POST /_client/agent/remove", c.mutating(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			HubURL string `json:"hub_url"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		if strings.TrimSpace(req.HubURL) == "" {
			writeJSONError(w, http.StatusBadRequest, "hub_url is required")
			return
		}
		if c.opts.Agent == nil {
			writeJSONError(w, http.StatusNotImplemented, "this build does not run a contributor agent")
			return
		}
		if err := c.opts.Agent.ForgetHub(req.HubURL); err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		c.changed()
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))

	// Approve a folder a hub asked this computer to share. Only the app's own UI can call this
	// (bridge header, same origin); the UI shows the full local path before asking.
	mux.HandleFunc("POST /_client/agent/approve-folder", c.mutating(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			HubURL string `json:"hub_url"`
			Path   string `json:"path"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		if c.opts.ApproveFolder == nil || c.opts.Agent == nil {
			writeJSONError(w, http.StatusNotImplemented, "this computer doesn't share folders")
			return
		}
		known := false
		for _, st := range c.opts.Agent.Status() {
			if st.HubURL == req.HubURL {
				known = true
			}
		}
		if !known || strings.TrimSpace(req.Path) == "" {
			writeJSONError(w, http.StatusBadRequest, "this computer doesn't contribute to that hub")
			return
		}
		if err := c.opts.ApproveFolder(req.HubURL, req.Path); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))

	mux.HandleFunc("POST /_client/agent/enroll", c.mutating(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Token    string `json:"token"`
			Name     string `json:"name"`
			ReadOnly bool   `json:"read_only"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		if err := c.EnrollActiveHub(r.Context(), req.Token, req.Name, req.ReadOnly); err != nil {
			writeJSONError(w, statusFor(err), err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))

	mux.HandleFunc("POST /_client/agent/enrollment", c.mutating(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Accept   bool   `json:"accept"`
			Name     string `json:"name"`
			ReadOnly bool   `json:"read_only"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		if err := c.ConfirmEnrollment(r.Context(), req.Accept, req.Name, req.ReadOnly); err != nil {
			writeJSONError(w, statusFor(err), err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))

	c.identityRoutes(mux)

	mux.HandleFunc("/_client/", func(w http.ResponseWriter, r *http.Request) {
		writeJSONError(w, http.StatusNotFound, "unknown client endpoint")
	})
	return mux
}

// mutating requires the bridge header on state-changing calls.
func (c *Core) mutating(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(bridgeHeader) == "" {
			writeJSONError(w, http.StatusForbidden, "missing "+bridgeHeader+" header")
			return
		}
		next(w, r)
	}
}

func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(v); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

func statusFor(err error) int {
	switch {
	case errors.Is(err, ErrUnknownHub):
		return http.StatusNotFound
	case errors.Is(err, ErrContributorUnsupported):
		return http.StatusNotImplemented
	default:
		return http.StatusBadRequest
	}
}
