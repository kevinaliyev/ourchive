package main

import (
	"log"
	"net/url"
	"strings"
	"sync"

	"github.com/ourchive/ourchive/client/internal/winlayout"
	"github.com/ourchive/ourchive/internal/clientcore"
	"github.com/wailsapp/wails/v3/pkg/application"
)

// appTitle is the window's title with no hub in use.
const appTitle = "ourchive"

// titleFor is the window's title: "ourchive - <hub>" for the hub in use, named by the label it
// was saved with, else the name the hub gives itself, else its address.
func titleFor(st clientcore.State) string {
	for _, h := range st.Hubs {
		if h.ID != st.ActiveHubID {
			continue
		}
		label := strings.TrimSpace(h.Name)
		if label == "" && h.Info != nil {
			label = strings.TrimSpace(h.Info.Name)
		}
		if label == "" {
			label = h.URL
			if u, err := url.Parse(h.URL); err == nil && u.Host != "" {
				label = u.Host
			}
		}
		if label == "" {
			break
		}
		return appTitle + " - " + label
	}
	return appTitle
}

// windowController sizes the one app window to its purpose: a compact, phone-sized window while
// nobody is signed in (so the login isn't lost in a huge frame), and the full window once a hub is
// signed in. Sizes come from winlayout and are always clamped to the screen's usable area, in
// device-independent pixels, so they are right at any display scaling. Wails makes the process
// per-monitor DPI aware itself.
type windowController struct {
	window *application.WebviewWindow

	mu    sync.Mutex
	mode  winlayout.Mode
	set   bool
	title string
}

// setTitle shows title in the title bar, taskbar and Alt+Tab, when it changed. Call it on the
// main thread.
func (c *windowController) setTitle(title string) {
	c.mu.Lock()
	if c.title == title {
		c.mu.Unlock()
		return
	}
	c.title = title
	c.mu.Unlock()
	c.window.SetTitle(title)
}

// modeFor is the window the current state calls for.
func modeFor(st clientcore.State) winlayout.Mode {
	for _, h := range st.Hubs {
		if h.SignedIn {
			return winlayout.ModeFor(true)
		}
	}
	return winlayout.ModeFor(false)
}

// apply resizes and recentres the window when the mode changes; it does nothing if the mode is the
// one already applied, so a user's own resizing of the full window is left alone. Call it on the
// main thread (application.InvokeSync).
func (c *windowController) apply(mode winlayout.Mode) {
	c.mu.Lock()
	if c.set && c.mode == mode {
		c.mu.Unlock()
		return
	}
	c.mode, c.set = mode, true
	c.mu.Unlock()

	var work winlayout.Size
	if screen, err := c.window.GetScreen(); err == nil && screen != nil {
		work = winlayout.Size{W: screen.WorkArea.Width, H: screen.WorkArea.Height}
	}
	l := winlayout.For(mode, work)
	log.Printf("window: mode %d, %dx%d (work area %dx%d)", mode, l.Size.W, l.Size.H, work.W, work.H)

	if c.window.IsMaximised() {
		c.window.Restore()
	}
	// Drop the old minimum first, or shrinking from the full window would be held at its size.
	// Apply resizable before sizing so frame-thickness changes on Windows don't shift the final size.
	c.window.SetMinSize(0, 0)
	c.window.SetResizable(l.Resizable)
	c.window.SetSize(l.Size.W, l.Size.H)
	c.window.SetMinSize(l.Min.W, l.Min.H)
	c.window.Center()
}

// follow applies the window for the current state, shows the window unless the app was started in
// the background, and then keeps the window's size and title matched to sign-in and hub changes.
// Run it from the ApplicationStarted event.
func (c *windowController) follow(core *clientcore.Core, shell *wailsShell, startHidden bool) {
	updates, _ := core.Subscribe()
	update := func() {
		st := core.Snapshot()
		mode, title := modeFor(st), titleFor(st)
		application.InvokeSync(func() {
			c.apply(mode)
			c.setTitle(title)
		})
	}
	go func() {
		update()
		if !startHidden {
			shell.ShowWindow()
		}
		for range updates {
			update()
		}
	}()
}
