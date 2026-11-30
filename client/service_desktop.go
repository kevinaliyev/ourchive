//go:build !ios && !android

package main

import (
	"context"
	"errors"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/ourchive/ourchive/internal/agentcore"
	"github.com/ourchive/ourchive/internal/agentlog"
	"github.com/ourchive/ourchive/internal/clientcore"
	"github.com/ourchive/ourchive/internal/devicekeys"
	"github.com/ourchive/ourchive/internal/hostservice"
	"github.com/ourchive/ourchive/internal/hubsession"
	"github.com/ourchive/ourchive/internal/ipc"
	"github.com/ourchive/ourchive/internal/prefs"
)

// serviceName is what this app's background service calls itself in the socket's hello, so the
// window can tell its own service (which it may stop or replace) from `ourchive-agent run`.
const serviceName = "ourchive-service"

// runServiceMode is `ourchive --service`: the background service (design §10). No window, no
// webview: it holds the agent lock, runs every hub's connection, counts usage, keeps the app's hub
// sessions and proxies the window's hub calls with them, signs in to hubs with this device's keys,
// and serves the local socket the window and `ourchive-agent status` use. It returns the process
// exit code.
func runServiceMode() int {
	logPath, closeLog, err := agentlog.Init(agentlog.Options{Name: "service.log"})
	defer closeLog()
	if err != nil {
		log.Printf("warning: log file unavailable (%s): %v", logPath, err)
	}
	log.Printf("ourchive service %s starting", version)

	lock, err := agentcore.AcquireInstanceLock("Ourchive background service")
	if err != nil {
		log.Printf("not starting: %v", err)
		if errors.Is(err, agentcore.ErrAlreadyRunning) {
			return 0
		}
		return 1
	}
	defer lock.Release()

	l, err := ipc.Listen(ipc.DefaultSocketPath())
	if err != nil {
		log.Printf("not starting: service socket: %v", err)
		return 1
	}

	sessions, err := hubsession.Open(clientcore.SessionsPath(appStatePath()))
	if err != nil {
		_ = l.Close()
		log.Printf("not starting: hub sessions: %v", err)
		return 1
	}
	// This device's keys and certificates: the service signs in to hubs with them and keeps them
	// signed in, so they stay signed in while the window is closed or the identity is locked.
	ring, err := devicekeys.Open(devicekeys.Options{Dir: identityDir()})
	if err != nil {
		_ = l.Close()
		log.Printf("not starting: device keys: %v", err)
		return 1
	}
	keeper := devicekeys.NewKeeper(ring, sessions)

	agentcore.EnableUsageFile(filepath.Join(agentcore.ConfigDir(), "usage.json"))
	agentcore.EnableHostHealthFiles(agentcore.HostHealthPaths())

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	// Stopping on purpose tells open windows to exit too (a crash doesn't, and the window starts
	// the service again).
	info := newServiceInfo()
	quit := func(reason string) { info.quit(reason, stop) }
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case sig := <-signals:
			quit("signal " + sig.String())
		case <-ctx.Done():
		}
	}()
	if ps, err := prefs.Open(prefs.DefaultPath(), log.Printf); err == nil {
		go ps.Watch(ctx, 5*time.Second, func(prefs.Preferences) {})
		agentcore.SetDeviceUploadCap(func() int { return ps.Get().UploadCap() })
		agentcore.SetMissingGrace(func() time.Duration { return ps.Get().Grace() })
	}

	runner := agentcore.New(agentcore.Options{MaxRetries: 5})
	srv := ipc.NewServer(serviceName, version)
	hostservice.Register(srv, runner, hostservice.Options{
		HubsDir:  agentcore.HubsDir(),
		Shutdown: func() { quit("shutdown requested over the service socket") },
	})
	proxy := hubsession.Register(ctx, srv, sessions, hubsession.ProxyOptions{ClientVersion: version})
	proxy.SetHooks(hubsession.Hooks{Unauthorized: keeper.Unauthorized})
	devicekeys.Register(srv, keeper)
	info.register(srv)
	go keeper.Run(ctx)
	go func() {
		if err := srv.Serve(ctx, l); err != nil {
			log.Printf("service socket stopped: %v", err)
		}
	}()
	engineDone := make(chan struct{})
	go func() {
		defer close(engineDone)
		_ = runner.Run(ctx)
	}()
	// The tray belongs to the service (design §10) wherever there is a desktop to show it on.
	if desktopSession() {
		if err := runServiceTray(ctx, runner, info, quit); err != nil {
			log.Printf("tray unavailable: %v", err)
		}
	} else {
		log.Print("no desktop session: running without a tray")
	}
	<-engineDone
	log.Print("ourchive service stopped")
	return 0
}
