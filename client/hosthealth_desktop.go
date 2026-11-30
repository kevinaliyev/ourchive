//go:build !ios && !android

package main

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/ourchive/ourchive/internal/agentcore"
	"github.com/ourchive/ourchive/internal/clientcore"
	"github.com/ourchive/ourchive/internal/hosthealth"
	"github.com/ourchive/ourchive/internal/ipc"
	"github.com/ourchive/ourchive/internal/prefs"
)

// Both ways of sharing answer the Host health page: the background service and the window's own
// engine.
var (
	_ clientcore.HostHealthSource = (*remoteAgent)(nil)
	_ clientcore.HostHealthSource = (*agentcore.Runner)(nil)
)

// enableHostHealth keeps the host-health record and event log on disk (design §11) and reads
// hosts.missing_grace from preferences.toml. The process that runs the engine calls it: the
// background service, or the window when it runs the engine itself.
func enableHostHealth(ctx context.Context) {
	agentcore.EnableHostHealthFiles(agentcore.HostHealthPaths())
	ps, err := prefs.Open(prefs.DefaultPath(), log.Printf)
	if err != nil {
		log.Printf("host health: hosts.missing_grace stays at its default: %v", err)
		return
	}
	go ps.Watch(ctx, 5*time.Second, func(prefs.Preferences) {})
	agentcore.SetMissingGrace(func() time.Duration { return ps.Get().Grace() })
}

// HostHealthReport asks the background service for the Host health page.
func (a *remoteAgent) HostHealthReport(ctx context.Context) (hosthealth.Report, error) {
	var rep hosthealth.Report
	err := a.Call(ctx, "host-health", nil, &rep)
	return rep, plainServiceError(err)
}

// HostHealthAction sends one click on the Host health page to the background service.
func (a *remoteAgent) HostHealthAction(ctx context.Context, req hosthealth.ActionRequest) (string, error) {
	var res struct {
		Message string `json:"message"`
	}
	err := a.Call(ctx, "host-health-action", req, &res)
	return res.Message, plainServiceError(err)
}

// plainServiceError keeps the service's own message ("removal is only offered…") without the
// protocol's error code, so the page can show it as it is.
func plainServiceError(err error) error {
	var ie *ipc.Error
	if errors.As(err, &ie) {
		if ie.Code == ipc.CodeUnknownMethod {
			return errors.New("the service sharing this computer's folders is older than this app and has no Host health page; restart it, or update ourchive-agent")
		}
		return errors.New(ie.Message)
	}
	return err
}
