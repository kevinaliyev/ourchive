//go:build !ios && !android

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
	"runtime"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"

	"github.com/ourchive/ourchive/internal/agentcore"
	"github.com/ourchive/ourchive/internal/agentstatus"
	"github.com/ourchive/ourchive/internal/clientcore"
	"github.com/ourchive/ourchive/internal/ipc"
)

// Service methods for the app's window (besides hostservice, hubsession and devicekeys):
//
//	service.info  -> {tray}, and registers the connection for a "quit" event
//
// The service pushes "quit" before it stops on purpose (tray Quit, the window's shutdown
// request, a stop signal), so open windows exit too instead of starting it again.
const (
	methodServiceInfo = "service.info"
	eventQuit         = "quit"
)

// serviceInfo answers service.info and tells the windows that asked when the service quits.
type serviceInfo struct {
	mu        sync.Mutex
	tray      bool
	followers map[*ipc.Conn]bool
	once      sync.Once
}

func newServiceInfo() *serviceInfo { return &serviceInfo{followers: map[*ipc.Conn]bool{}} }

func (s *serviceInfo) register(srv *ipc.Server) {
	srv.Handle(methodServiceInfo, func(_ context.Context, c *ipc.Conn, _ json.RawMessage) (any, error) {
		s.mu.Lock()
		if !s.followers[c] {
			s.followers[c] = true
			context.AfterFunc(c.Context(), func() {
				s.mu.Lock()
				delete(s.followers, c)
				s.mu.Unlock()
			})
		}
		tray := s.tray
		s.mu.Unlock()
		return map[string]bool{"tray": tray}, nil
	})
}

func (s *serviceInfo) setTray(on bool) {
	s.mu.Lock()
	s.tray = on
	s.mu.Unlock()
}

// quit tells every window that asked to exit, once, then runs stop.
func (s *serviceInfo) quit(reason string, stop func()) {
	s.once.Do(func() {
		log.Printf("stopping: %s", reason)
		s.mu.Lock()
		conns := make([]*ipc.Conn, 0, len(s.followers))
		for c := range s.followers {
			conns = append(conns, c)
		}
		s.mu.Unlock()
		for _, c := range conns {
			_ = c.Send(eventQuit, nil)
		}
		stop()
	})
}

// desktopSession reports whether this process can show a tray: always on Windows and macOS, and
// on other systems when a display is set (systemd may start the service before the desktop does,
// or on a machine without one).
func desktopSession() bool {
	switch runtime.GOOS {
	case "windows", "darwin":
		return true
	}
	return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
}

// runServiceTray shows the tray from the service until ctx ends or the user picks Quit, which
// calls quit. It returns when the tray is gone. It must run on the main goroutine.
func runServiceTray(ctx context.Context, runner *agentcore.Runner, info *serviceInfo, quit func(reason string)) error {
	notifier := notifications.New()
	app := application.New(application.Options{
		Name:        "Ourchive",
		Description: "Ourchive background service",
		Services:    []application.Service{application.NewService(notifier)},
		Mac: application.MacOptions{
			ActivationPolicy: application.ActivationPolicyAccessory,
			ApplicationShouldTerminateAfterLastWindowClosed: false,
		},
		Windows: application.WindowsOptions{DisableQuitOnLastWindowClosed: true},
		Linux: application.LinuxOptions{
			DisableQuitOnLastWindowClosed: true,
			ProgramName:                   "ourchive",
			// Not the window's ID: GTK hands a second process with the same ID to the first.
			ApplicationID: appID + ".service",
		},
		OnShutdown: func() { quit("Quit in the tray") },
	})
	newTray(app, &serviceTray{runner: runner, notifier: notifier}).start()
	context.AfterFunc(ctx, app.Quit)
	info.setTray(true)
	defer info.setTray(false)
	log.Print("tray shown by the background service")
	return app.Run()
}

// serviceTray is the service's tray host: the sharing status of the engine it runs.
type serviceTray struct {
	runner   *agentcore.Runner
	notifier *notifications.NotificationService
}

func (s *serviceTray) snapshot() clientcore.State {
	st := s.runner.Status()
	return clientcore.State{Platform: clientcore.PlatformInfo{Contributor: true}, Agent: st, AgentSummary: agentstatus.Summarize(st)}
}

func (s *serviceTray) subscribe() (<-chan struct{}, func()) {
	updates, cancel := s.runner.Subscribe()
	out := make(chan struct{}, 1)
	go func() {
		defer close(out)
		for range updates {
			select {
			case out <- struct{}{}:
			default:
			}
		}
	}()
	return out, cancel
}

func (s *serviceTray) retryAll() { s.runner.RetryAll() }

// openWindow starts the app's window; a window that already runs comes forward instead (Wails
// hands the second launch to it).
func (s *serviceTray) openWindow() {
	// The tray click makes this process the foreground one; pass that on to the window.
	allowForegroundHandoff()
	exe, err := os.Executable()
	if err == nil {
		err = startWindow(exe)
	}
	if err != nil {
		log.Printf("open the window: %v", err)
	}
}

func (s *serviceTray) notify(title, body string) {
	id := make([]byte, 8)
	_, _ = rand.Read(id)
	if err := s.notifier.SendNotification(notifications.NotificationOptions{
		ID: "ourchive-" + hex.EncodeToString(id), Title: title, Body: body,
	}); err != nil {
		log.Printf("notification failed: %v", err)
	}
}
