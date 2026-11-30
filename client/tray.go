package main

import (
	"log"
	"os"
	"path/filepath"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"github.com/ourchive/ourchive/internal/agentlog"
	"github.com/ourchive/ourchive/internal/agentstatus"
	"github.com/ourchive/ourchive/internal/clientcore"
	"github.com/ourchive/ourchive/internal/loginstart"

	"github.com/ourchive/ourchive/client/internal/trayui"
)

// trayHost is what the tray shows and does. The background service is the usual host (design
// §10: the tray lives in the service); the window hosts it only when no service with a tray
// answers.
type trayHost interface {
	// snapshot is the state the status row and icon describe.
	snapshot() clientcore.State
	// subscribe fires after every change to snapshot.
	subscribe() (<-chan struct{}, func())
	retryAll()
	openWindow()
	notify(title, body string)
}

// tray is the always-present control surface: it shows whether this computer is contributing,
// and offers Open, Retry, Start at login and Quit without needing the window or a console.
type tray struct {
	app  *application.App
	host trayHost

	systray   *application.SystemTray
	statusRow *application.MenuItem
	retryRow  *application.MenuItem
	loginRow  *application.MenuItem
	menu      *application.Menu

	mu          sync.Mutex
	lastSummary agentstatus.Summary
}

func newTray(app *application.App, host trayHost) *tray {
	return &tray{app: app, host: host, lastSummary: agentstatus.SummaryNone}
}

// loginEntry is the login item: the background service (`ourchive --service`), which shows the
// tray and runs sharing. It replaces the old item that started the window in the tray.
func loginEntry() (loginstart.Entry, error) {
	exe, err := os.Executable()
	if err != nil {
		return loginstart.Entry{}, err
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	return loginstart.Entry{
		Name:        "Ourchive",
		Label:       "com.ourchive.service",
		Unit:        "ourchive",
		Description: "Ourchive background service (sharing and hub sign-in)",
		Exe:         exe,
		Args:        []string{serviceFlag},
		Legacy:      []string{backgroundFlag},
	}, nil
}

// migrateLoginItem replaces the old login item (the window in the tray) with the service's, so
// the next login starts sharing without a window. It changes nothing when Start at login is off.
func migrateLoginItem() {
	e, err := loginEntry()
	if err != nil {
		return
	}
	if moved, err := loginstart.MigrateLegacy(e); err != nil {
		log.Printf("start at login: moving the old login item: %v", err)
	} else if moved {
		log.Print("start at login now starts the background service instead of the window")
	}
}

func startAtLoginEnabled() bool {
	e, err := loginEntry()
	if err != nil {
		return false
	}
	on, err := loginstart.Enabled(e)
	if err != nil {
		log.Printf("start at login: %v", err)
	}
	return on
}

func (t *tray) start() {
	t.systray = t.app.SystemTray.New()
	t.menu = t.app.Menu.New()

	t.menu.Add("Open Ourchive").OnClick(func(*application.Context) { t.host.openWindow() })
	t.menu.AddSeparator()
	t.statusRow = t.menu.Add("Not contributing").SetEnabled(false)
	t.retryRow = t.menu.Add("Retry connections").OnClick(func(*application.Context) {
		t.host.retryAll()
	})
	t.menu.AddSeparator()
	t.loginRow = t.menu.AddCheckbox("Start at login", startAtLoginEnabled()).OnClick(func(ctx *application.Context) {
		t.setStartAtLogin(ctx.ClickedMenuItem().Checked())
	})
	t.menu.Add("Show log file").OnClick(func(*application.Context) {
		if err := t.app.Browser.OpenFile(filepath.Dir(agentlog.DefaultPath("client.log"))); err != nil {
			log.Printf("open logs folder: %v", err)
		}
	})
	t.menu.AddSeparator()
	t.menu.Add("Quit Ourchive").OnClick(func(*application.Context) { t.app.Quit() })

	t.systray.SetMenu(t.menu)
	t.systray.OnClick(func() { t.host.openWindow() })
	t.render(t.host.snapshot()) // before app.Run: Wails stores these and applies them at startup

	// Follow state only once the app runs: tray and menu updates have to happen on the main
	// thread, and InvokeSync is unavailable before app.Run.
	t.app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		updates, _ := t.host.subscribe()
		go func() {
			for range updates {
				st := t.host.snapshot()
				application.InvokeSync(func() { t.render(st) })
			}
		}()
	})
}

func (t *tray) setStartAtLogin(on bool) {
	e, err := loginEntry()
	if err == nil {
		if on {
			err = loginstart.Enable(e)
		} else {
			err = loginstart.Disable(e)
		}
	}
	if err != nil {
		log.Printf("start at login: %v", err)
		t.host.notify("Ourchive", "Could not change Start at login: "+err.Error())
		t.loginRow.SetChecked(!on)
		t.menu.Update()
		return
	}
	log.Printf("start at login: %v", on)
}

func (t *tray) render(st clientcore.State) {
	summary := st.AgentSummary
	label, tooltip := trayui.Describe(st)

	t.mu.Lock()
	prev := t.lastSummary
	t.lastSummary = summary
	t.mu.Unlock()

	t.systray.SetIcon(trayui.StatusIcon(summary))
	t.systray.SetTooltip(tooltip)
	t.statusRow.SetLabel(label)
	t.retryRow.SetEnabled(summary == agentstatus.SummaryFailed || summary == agentstatus.SummaryDegraded)
	t.menu.Update()

	// Tell the user once when everything has stopped retrying, and once when it recovers.
	switch {
	case summary == agentstatus.SummaryFailed && prev != agentstatus.SummaryFailed:
		t.host.notify("Ourchive can't reach your hubs", "Contributing is paused. Choose Retry connections in the tray when you're back online.")
	case prev == agentstatus.SummaryFailed && summary == agentstatus.SummaryOK:
		t.host.notify("Ourchive reconnected", "This computer is contributing again.")
	}
}

// windowTray is the window's tray host, for when the window runs sharing itself.
type windowTray struct {
	core        *clientcore.Core
	shell       *wailsShell
	contributor *contributor
}

func (w windowTray) snapshot() clientcore.State { return w.core.Snapshot() }
func (w windowTray) subscribe() (<-chan struct{}, func()) {
	return w.core.Subscribe()
}
func (w windowTray) retryAll()                 { w.contributor.retryAll() }
func (w windowTray) openWindow()               { w.shell.ShowWindow() }
func (w windowTray) notify(title, body string) { w.shell.Notify(title, body) }
