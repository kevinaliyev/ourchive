// Package hostservice is the per-user background service's API over internal/ipc: what the app
// window and the CLI may ask the process that runs the agent engine.
//
// Methods (protocol version 1):
//
//	status                -> []agentstatus.HubStatus
//	retry {hub_url}       -> {"ok": bool}      (empty hub_url retries every hub)
//	subscribe             -> {"ok": true}, then "status" events with []agentstatus.HubStatus
//	add-hub {config_path} -> {"ok": true}      (a config the window just enrolled)
//	shutdown              -> {"ok": true}      (only the app's own service offers it)
//	host-health           -> hosthealth.Report (the app's Host health page)
//	host-health-action hosthealth.ActionRequest -> {"ok": true, "message": "…"}
//
// The app's background service (`ourchive --service`) serves it, or `ourchive-agent run` when
// that holds the agent lock; the app window and `ourchive-agent status` are its clients.
package hostservice

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/ourchive/ourchive/internal/agentstatus"
	"github.com/ourchive/ourchive/internal/hosthealth"
	"github.com/ourchive/ourchive/internal/ipc"
)

// Engine is the part of agentcore.Runner the service exposes.
type Engine interface {
	Status() []agentstatus.HubStatus
	Subscribe() (<-chan []agentstatus.HubStatus, func())
	Retry(hubURL string) bool
	RetryAll()
	AddHub(configPath string) error
	ForgetHub(hubURL string) error
}

// HealthEngine is the host-health part of agentcore.Runner (design §11). An Engine that has it
// also serves host-health and host-health-action.
type HealthEngine interface {
	HostHealth() hosthealth.Report
	HostHealthAction(ctx context.Context, req hosthealth.ActionRequest) (string, error)
}

// Options are the extras a service offers.
type Options struct {
	// HubsDir is the only folder add-hub accepts configs from (agentcore.HubsDir()).
	HubsDir string
	// Shutdown, when set, offers the "shutdown" method: the app window asks its own service to
	// stop when the user quits, or when it's a different version.
	Shutdown func()
}

// Register adds the service methods for e to s.
func Register(s *ipc.Server, e Engine, opts ...Options) {
	var o Options
	if len(opts) > 0 {
		o = opts[0]
	}
	s.Handle("add-hub", func(_ context.Context, _ *ipc.Conn, params json.RawMessage) (any, error) {
		var req struct {
			ConfigPath string `json:"config_path"`
		}
		if err := json.Unmarshal(params, &req); err != nil || req.ConfigPath == "" {
			return nil, &ipc.Error{Code: ipc.CodeBadRequest, Message: "params must be {\"config_path\": \"…\"}"}
		}
		// Only hub configs in the agent's own folder: the socket is the user's, but nothing else
		// should be able to point the engine at an arbitrary file.
		if !insideDir(o.HubsDir, req.ConfigPath) || !strings.EqualFold(filepath.Ext(req.ConfigPath), ".json") {
			return nil, &ipc.Error{Code: ipc.CodeBadRequest, Message: "config_path must be a hub config in the agent's hubs folder"}
		}
		if err := e.AddHub(req.ConfigPath); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil
	})
	s.Handle("remove-hub", func(_ context.Context, _ *ipc.Conn, params json.RawMessage) (any, error) {
		var req struct {
			HubURL string `json:"hub_url"`
		}
		if err := json.Unmarshal(params, &req); err != nil || strings.TrimSpace(req.HubURL) == "" {
			return nil, &ipc.Error{Code: ipc.CodeBadRequest, Message: "params must be {\"hub_url\": \"…\"}"}
		}
		if err := e.ForgetHub(req.HubURL); err != nil {
			return nil, &ipc.Error{Code: ipc.CodeFailed, Message: err.Error()}
		}
		return map[string]bool{"ok": true}, nil
	})
	if o.Shutdown != nil {
		s.Handle("shutdown", func(context.Context, *ipc.Conn, json.RawMessage) (any, error) {
			go o.Shutdown()
			return map[string]bool{"ok": true}, nil
		})
	}
	s.Handle("status", func(context.Context, *ipc.Conn, json.RawMessage) (any, error) {
		return e.Status(), nil
	})
	if he, ok := e.(HealthEngine); ok {
		s.Handle("host-health", func(context.Context, *ipc.Conn, json.RawMessage) (any, error) {
			return he.HostHealth(), nil
		})
		// Each call is one click on the Host health page; the engine checks what's allowed (removal
		// only after the grace period) and never touches files on disk.
		s.Handle("host-health-action", func(ctx context.Context, _ *ipc.Conn, params json.RawMessage) (any, error) {
			var req hosthealth.ActionRequest
			if err := json.Unmarshal(params, &req); err != nil || req.HubURL == "" || req.Action == "" {
				return nil, &ipc.Error{Code: ipc.CodeBadRequest, Message: "params must be {\"hub_url\": \"…\", \"action\": \"…\", …}"}
			}
			msg, err := he.HostHealthAction(ctx, req)
			if err != nil {
				return nil, &ipc.Error{Code: ipc.CodeFailed, Message: err.Error()}
			}
			return map[string]any{"ok": true, "message": msg}, nil
		})
	}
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

func insideDir(dir, path string) bool {
	if dir == "" {
		return false
	}
	d, err1 := filepath.Abs(dir)
	p, err2 := filepath.Abs(path)
	if err1 != nil || err2 != nil {
		return false
	}
	rel, err := filepath.Rel(d, p)
	return err == nil && rel != "." && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel) && !strings.ContainsAny(rel, `/\`)
}
