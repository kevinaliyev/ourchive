package clientcore

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
)

// PathPicker is implemented by a Shell that can show the system's folder or file picker over the
// app's window. The window shows it, not the background service: a dialog the service opens has
// no window to belong to, so it can open behind the app and drop behind it on the next click.
type PathPicker interface {
	// PickPath asks for a folder (or a file). An empty path and nil error mean "cancelled".
	PickPath(folder bool) (string, error)
}

// StuckService is implemented by an Agent that stands in while the app's own background service
// holds this computer's sharing (and the agent lock) but doesn't answer the window. Until one of
// the ways out works, contributing shows as unavailable with ServiceProblem as the reason.
type StuckService interface {
	// ServiceProblem says why sharing can't be shown here, or is empty once it can.
	ServiceProblem() string
	// RetryService tries to reach the service again.
	RetryService(ctx context.Context) error
	// StopService ends the service that doesn't answer and shares from this window instead.
	StopService(ctx context.Context) error
}

// CLIAgent is the desktop app's way to take over from the command-line agent (`ourchive-agent
// run`) where it was set to start at login before the app, or holds this computer's sharing:
// its console window opens at every login, and while it holds the agent lock the app can't share.
type CLIAgent interface {
	// CLIAgentNote says what the command-line agent does here, or "" when there's nothing to
	// take over (any more).
	CLIAgentNote() string
	// TakeOverFromCLI removes the agent's login entry, has the app start at login instead, and
	// stops the agent if it holds sharing without answering, so the app shares instead. Nothing
	// shared is removed. It returns what happened, for the person who asked.
	TakeOverFromCLI(ctx context.Context) (string, error)
}

// serviceProblem is the stand-in agent's reason, or "" when sharing works normally.
func (c *Core) serviceProblem() string {
	if s, ok := c.opts.Agent.(StuckService); ok {
		return s.ServiceProblem()
	}
	return ""
}

// contributesTo reports whether this computer's agent has a connection to hubURL.
func (c *Core) contributesTo(hubURL string) bool {
	if c.opts.Agent == nil || hubURL == "" {
		return false
	}
	for _, st := range c.opts.Agent.Status() {
		if st.HubURL == hubURL {
			return true
		}
	}
	return false
}

// localAgentRoutes are the bridge routes for this computer's own sharing that need the window.
func (c *Core) localAgentRoutes(mux *http.ServeMux) {
	// The folder and file pickers for this computer, shown over the app's window. A pick is the
	// person here choosing what to share, so it approves the path for that hub, as a pick in the
	// agent's own picker does. Only the app's UI can call it (bridge header, same origin).
	mux.HandleFunc("POST /_client/agent/pick", c.mutating(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			HubURL string `json:"hub_url"`
			Kind   string `json:"kind"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		if req.Kind != "folder" && req.Kind != "file" {
			writeJSONError(w, http.StatusBadRequest, `kind must be "folder" or "file"`)
			return
		}
		picker, ok := c.shell.(PathPicker)
		if !ok || c.opts.ApproveFolder == nil || c.opts.Agent == nil {
			writeJSONError(w, http.StatusNotImplemented, "this app can't show a picker here")
			return
		}
		if !c.contributesTo(req.HubURL) {
			writeJSONError(w, http.StatusBadRequest, "this computer doesn't contribute to that hub")
			return
		}
		path, err := picker.PickPath(req.Kind == "folder")
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "the picker didn't open: "+err.Error())
			return
		}
		if strings.TrimSpace(path) == "" {
			writeJSON(w, http.StatusOK, map[string]bool{"cancelled": true})
			return
		}
		if err := c.opts.ApproveFolder(req.HubURL, path); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"path": path, "name": filepath.Base(path), "kind": req.Kind})
	}))

	// The ways out when the app's own background service holds sharing but doesn't answer.
	mux.HandleFunc("POST /_client/agent/service", c.mutating(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Action string `json:"action"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		if req.Action == "take-over" {
			if c.opts.CLIAgent == nil || c.opts.CLIAgent.CLIAgentNote() == "" {
				writeJSONError(w, http.StatusConflict, "there's no ourchive-agent to take over from on this computer")
				return
			}
			msg, err := c.opts.CLIAgent.TakeOverFromCLI(r.Context())
			c.changed()
			if err != nil {
				writeJSONError(w, http.StatusBadGateway, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
			return
		}
		stuck, ok := c.opts.Agent.(StuckService)
		if !ok || stuck.ServiceProblem() == "" {
			writeJSONError(w, http.StatusConflict, "the background service is answering")
			return
		}
		var err error
		switch req.Action {
		case "retry":
			err = stuck.RetryService(r.Context())
		case "stop":
			err = stuck.StopService(r.Context())
		default:
			writeJSONError(w, http.StatusBadRequest, `action must be "retry", "stop" or "take-over"`)
			return
		}
		c.changed()
		if err != nil {
			writeJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))
}
