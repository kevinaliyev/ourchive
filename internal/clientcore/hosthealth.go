package clientcore

import (
	"context"
	"net/http"
	"time"

	"github.com/ourchive/ourchive/internal/hosthealth"
)

// HostHealthSource is implemented by an Agent that can show the Host health page (design §11):
// the engine itself (agentcore.Runner) or the background service's client.
type HostHealthSource interface {
	HostHealthReport(ctx context.Context) (hosthealth.Report, error)
	// HostHealthAction carries out one click and returns what to tell the user.
	HostHealthAction(ctx context.Context, req hosthealth.ActionRequest) (string, error)
}

func (c *Core) hostHealth() HostHealthSource {
	if s, ok := c.opts.Agent.(HostHealthSource); ok {
		return s
	}
	return nil
}

// hostHealthRoutes serve the app's Host health page: this device's shares and referenced files
// on every hub, and the local event log. Hubs never see the page; they only get status fields.
func (c *Core) hostHealthRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /_client/host-health", func(w http.ResponseWriter, r *http.Request) {
		src := c.hostHealth()
		if src == nil {
			writeJSONError(w, http.StatusNotImplemented, "this computer doesn't share folders")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		rep, err := src.HostHealthReport(ctx)
		if err != nil {
			writeJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, rep)
	})

	// One click on the page. Only the app's own UI can call it (bridge header, same origin); the
	// engine decides what's allowed, and nothing it does deletes or moves files on disk.
	mux.HandleFunc("POST /_client/host-health/action", c.mutating(func(w http.ResponseWriter, r *http.Request) {
		src := c.hostHealth()
		if src == nil {
			writeJSONError(w, http.StatusNotImplemented, "this computer doesn't share folders")
			return
		}
		var req hosthealth.ActionRequest
		if !decodeJSON(w, r, &req) {
			return
		}
		if req.HubURL == "" || req.Action == "" {
			writeJSONError(w, http.StatusBadRequest, "hub_url and action are required")
			return
		}
		// Relinking, removing and repointing wait for the hub's answer (up to 15 s).
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		msg, err := src.HostHealthAction(ctx, req)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
	}))
}
