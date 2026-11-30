// Command ourchive is the Ourchive desktop client: the hub web UI in a native window and a tray
// icon. On desktop platforms the same executable also runs as the background service
// (`ourchive --service`) that shares this computer's folders and keeps the hub sessions; the
// window starts it and drives it over the local socket.
//
// Closing the window hides it to the tray; the agent keeps contributing. Connection problems show
// up as the tray icon's colour, a notification and a Retry item instead of a console window that
// has to stay open.
package main

import (
	"context"
	"embed"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"

	"github.com/ourchive/ourchive/internal/agentcore"
	"github.com/ourchive/ourchive/internal/agentlog"
	"github.com/ourchive/ourchive/internal/clientcore"
	"github.com/ourchive/ourchive/internal/prefs"
	ourversion "github.com/ourchive/ourchive/internal/version"
)

// The web UI built with `npm run build:client` in ../web lands here.
//
//go:embed all:frontend/dist
var embedded embed.FS

// version starts as the shared internal/version, the same one hubs report. CI sets it from a
// generated version_release.go; for a local build use
// -ldflags "-X github.com/ourchive/ourchive/internal/version.Version=v0.4.0". "-X main.version"
// does nothing, because this variable is set from another package's.
var version = ourversion.Version

const appID = "com.ourchive.client"

// backgroundFlag starts the window hidden. Older login items passed it; the login item now
// starts the background service instead (serviceFlag), which shows the tray.
const backgroundFlag = "--background"

// serviceFlag runs this executable as the background service: sharing, hub sessions, key
// sign-in and the tray, with no window.
const serviceFlag = "--service"

// logArgs is the command line as the log shows it. An ourchive:// link keeps its hub but loses
// every other value: a sign-in link carries a one-time code, and a join link an invite.
func logArgs(args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = a
		if !strings.HasPrefix(strings.ToLower(a), "ourchive:") {
			continue
		}
		u, err := url.Parse(a)
		if err != nil {
			out[i] = "ourchive:(unreadable link)"
			continue
		}
		if u.RawQuery == "" && u.Fragment == "" {
			continue
		}
		q := u.Query()
		for k := range q {
			if k != "hub" {
				q.Set(k, "hidden")
			}
		}
		u.RawQuery, u.Fragment, u.RawFragment = q.Encode(), "", ""
		out[i] = u.String()
	}
	return out
}

// logFile is where this run's log goes; fatal errors point the user at it.
var logFile string

// fatalf records a startup failure and, on Windows (no console), shows it in a message box before
// exiting, so the app never just vanishes.
func fatalf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	log.Print("fatal: " + msg)
	showFatal(msg + "\n\nDetails: " + logFile)
	os.Exit(1)
}

func main() {
	background := flag.Bool(strings.TrimPrefix(backgroundFlag, "--"), false, "start hidden in the system tray")
	service := flag.Bool(strings.TrimPrefix(serviceFlag, "--"), false, "run the background service that shares this computer's folders (no window)")
	flag.Parse()
	if *service {
		// The window starts this; it runs sharing so closing or crashing the window doesn't stop it.
		os.Exit(runServiceMode())
	}

	logPath, closeLog, err := agentlog.Init(agentlog.Options{Name: "client.log"})
	defer closeLog()
	logFile = logPath
	if err != nil {
		log.Printf("warning: log file unavailable (%s): %v", logPath, err)
	}
	log.Printf("ourchive client %s starting (args: %q)", version, logArgs(os.Args[1:]))
	// Before Wails hands a second launch (an ourchive:// link) to the running copy.
	allowForegroundHandoff()
	go registerURLScheme()
	defer func() {
		if r := recover(); r != nil {
			log.Printf("panic: %v\n%s", r, debug.Stack())
			showFatal(fmt.Sprintf("ourchive crashed: %v\n\nDetails: %s", r, logFile))
			closeLog()
			os.Exit(2)
		}
	}()

	assets, err := fs.Sub(embedded, "frontend/dist")
	if err != nil {
		fatalf("frontend assets: %v", err)
	}

	shell := &wailsShell{}
	// Wails hands a second launch (an ourchive:// link, or starting the app again) to the running
	// copy inside application.New, and that process exits there. So the app is built first, and
	// only the copy that stays connects to (or starts) the background service and loads the
	// state. Wails' callbacks that need those wait for ready.
	var (
		contributor *contributor
		core        *clientcore.Core
		ready       = make(chan struct{})
	)
	notifier := notifications.New()
	app := application.New(application.Options{
		Name:        "ourchive",
		Description: "ourchive desktop client",
		Services:    []application.Service{application.NewService(notifier)},
		Assets: application.AssetOptions{
			Handler:        application.AssetFileServerFS(assets),
			Middleware:     afterReady(ready, func() application.Middleware { return core.Middleware }),
			DisableLogging: true,
		},
		Mac: application.MacOptions{
			ApplicationShouldTerminateAfterLastWindowClosed: false,
		},
		Windows: application.WindowsOptions{
			DisableQuitOnLastWindowClosed: true,
		},
		Linux: application.LinuxOptions{
			DisableQuitOnLastWindowClosed: true,
			ProgramName:                   "ourchive",
			ApplicationID:                 appID,
		},
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID: appID,
			// Windows and Linux start a second process for ourchive:// links and plain relaunches;
			// forward the link and surface the running window instead.
			OnSecondInstanceLaunch: func(data application.SecondInstanceData) {
				<-ready
				handled := false
				for _, arg := range data.Args {
					if isDeepLink(arg) {
						handleDeepLink(core, shell, arg)
						handled = true
					}
				}
				if !handled {
					shell.ShowWindow()
				}
			},
		},
		OnShutdown: func() {
			select {
			case <-ready:
				contributor.stop()
				core.Close()
			default:
			}
		},
	})
	shell.app = app
	shell.notifier = notifier

	// Only the first copy gets here.
	contributor = startContributor()
	defer contributor.stop()
	if !isMobile {
		// Start at login now starts the background service; replace the old item that started
		// the window in the tray.
		go migrateLoginItem()
	}

	core, err = clientcore.New(clientcore.Options{
		StatePath:       appStatePath(),
		Sessions:        contributor.sessions,
		Device:          contributor.device,
		Version:         version,
		Shell:           shell,
		Agent:           contributor.agent,
		Enroll:          contributor.enroll,
		LinkHost:        contributor.linkHost,
		ApproveFolder:   contributor.approveFolder,
		Mobile:          isMobile,
		ContributorNote: contributor.note,
		CLIAgent:        contributor.cliAgent(),
		IdentityDir:     identityDir(),
		PreferencesPath: prefs.DefaultPath(),
	})
	if err != nil {
		fatalf("could not load the app's saved state: %v", err)
	}

	// The device-wide upload cap (hosts.upload_cap_mbps) is split across the hubs this computer
	// is serving; it's read on each transfer, so a change applies to the next one.
	agentcore.SetDeviceUploadCap(func() int { return core.Preferences().UploadCap() })
	close(ready)

	window := app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:  "main",
		Title: appTitle,
		// Desktop windows start hidden and are sized and shown by windowController once the app
		// runs and the screen's usable area is known; Wails starts the process DPI-aware.
		Width:            420,
		Height:           640,
		URL:              "/",
		Hidden:           *background || !isMobile,
		BackgroundColour: application.NewRGB(17, 17, 19),
	})
	shell.window = window

	if !isMobile {
		// Closing the window keeps the app (and the contributor agent) running in the tray.
		window.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
			window.Hide()
			e.Cancel()
		})
		app.Event.OnApplicationEvent(events.Mac.ApplicationShouldHandleReopen, func(*application.ApplicationEvent) {
			shell.ShowWindow()
		})
		// The background service shows the tray when it runs; the window only stands in for it.
		if !contributor.serviceTray {
			newTray(app, windowTray{core: core, shell: shell, contributor: contributor}).start()
		}
		// Quit in the service's tray closes the window too.
		contributor.onServiceQuit(app.Quit)

		windows := &windowController{window: window}
		app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
			setSmallWindowIcon(window)
			windows.follow(core, shell, *background)
		})
	}

	// macOS delivers ourchive:// links as an event; Windows and Linux pass them as the first
	// argument of a cold start, which Wails also reports through this event.
	app.Event.OnApplicationEvent(events.Common.ApplicationLaunchedWithUrl, func(e *application.ApplicationEvent) {
		if u := e.Context().URL(); isDeepLink(u) {
			handleDeepLink(core, shell, u)
		}
	})
	app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		go func() {
			if ok, err := notifier.CheckNotificationAuthorization(); err == nil && !ok {
				_, _ = notifier.RequestNotificationAuthorization()
			}
		}()
	})

	contributor.run(context.Background())

	if err := app.Run(); err != nil {
		fatalf("the app window could not start: %v", err)
	}
	log.Print("ourchive client exiting normally")
}

// identityDir holds the identity and this device's keys (device.secret, device.certs). The window
// keeps the identity; the background service holds the device keys.
func identityDir() string { return filepath.Join(agentcore.ConfigDir(), "identity") }

// appStatePath is the window's saved hubs (state.json). Hub sessions sit beside it in
// sessions.json (clientcore.SessionsPath), which the background service keeps when it runs.
func appStatePath() string {
	return filepath.Join(agentcore.ConfigDir(), "client", "state.json")
}

// afterReady is the asset middleware mw returns once ready is closed. Wails builds its asset
// server inside application.New, before the core exists; requests only come once the window
// loads, after that.
func afterReady(ready <-chan struct{}, mw func() application.Middleware) application.Middleware {
	return func(next http.Handler) http.Handler {
		var (
			once sync.Once
			h    http.Handler
		)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			once.Do(func() {
				<-ready
				h = mw()(next)
			})
			h.ServeHTTP(w, r)
		})
	}
}

func isDeepLink(s string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(s)), clientcore.DeepLinkScheme+"://")
}

// handleDeepLink runs off the calling thread: completing a sign-in calls the hub, and Wails may
// deliver these callbacks on the UI thread.
func handleDeepLink(core *clientcore.Core, shell *wailsShell, link string) {
	go func() {
		if err := core.HandleDeepLink(link); err != nil {
			log.Printf("deep link rejected: %v", err)
			shell.Notify("ourchive", err.Error())
		}
	}()
}
