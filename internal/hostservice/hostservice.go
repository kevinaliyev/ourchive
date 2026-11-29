// Package hostservice is the per-user background service's API over internal/ipc: what the app
// window and the CLI may ask the process that runs the agent engine.
//
// Methods (protocol version 1):
//
//	status                -> []agentstatus.HubStatus
//	retry {hub_url}       -> {"ok": bool}      (empty hub_url retries every hub)
//	subscribe             -> {"ok": true}, then "status" events with []agentstatus.HubStatus
//
// Phase 4 of the identity and devices design moves the engine, hub proxy and tray into this
// service; for now whichever process holds the agent lock (ourchive-agent run, or the desktop
// app) serves it.
package hostservice

import (
	"context"
	"encoding/json"

	"github.com/ourchive/ourchive/internal/agentstatus"
	"github.com/ourchive/ourchive/internal/ipc"
)

// Engine is the part of agentcore.Runner the service exposes.
type Engine interface {
	Status() []agentstatus.HubStatus
	Subscribe() (<-chan []agentstatus.HubStatus, func())
	Retry(hubURL string) bool
	RetryAll()
}

// Register adds the service methods for e to s.
func Register(s *ipc.Server, e Engine) {
	s.Handle("status", func(context.Context, *ipc.Conn, json.RawMessage) (any, error) {
		return e.Status(), nil
	})
	s.Handle("retry", func(_ context.Context, _ *ipc.Conn, params json.RawMessage) (any, error) {
		var req struct {
			HubURL string `json:"hub_url"`
		}
		if len(params) > 0 {
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, &ipc.Error{Code: ipc.CodeBadRequest, Message: "params must be {\"hub_url\": \"…\"}"}
			}
		}
		if req.HubURL == "" {
			e.RetryAll()
			return map[string]bool{"ok": true}, nil
		}
		return map[string]bool{"ok": e.Retry(req.HubURL)}, nil
	})
	s.Handle("subscribe", func(_ context.Context, c *ipc.Conn, _ json.RawMessage) (any, error) {
		updates, cancel := e.Subscribe()
		go func() {
			defer cancel()
			for {
				select {
				case <-c.Context().Done():
					return
				case snap, ok := <-updates:
					if !ok {
						return
					}
					if err := c.Send("status", snap); err != nil {
						return
					}
				}
			}
		}()
		return map[string]bool{"ok": true}, nil
	})
}
