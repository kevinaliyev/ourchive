package main

import (
	"crypto/rand"
	"encoding/hex"
	"log"
	"strings"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"
)

// wailsShell implements clientcore.Shell with Wails' native APIs.
type wailsShell struct {
	app      *application.App
	window   *application.WebviewWindow
	notifier *notifications.NotificationService
}

func (s *wailsShell) OpenExternal(url string) error {
	return s.app.Browser.OpenURL(url)
}

func (s *wailsShell) SaveFileDialog(suggestedName string) (string, error) {
	d := s.app.Dialog.SaveFile().
		SetFilename(suggestedName).
		CanCreateDirectories(true)
	if s.window != nil {
		d = d.AttachToWindow(s.window)
	}
	return dialogResult(d.PromptForSingleSelection())
}

// PickPath shows the system's folder (or file) picker for sharing from this computer
// (clientcore.PathPicker). It belongs to the app's window, so it opens in front of it and stays
// there while it's open; the service's own picker has no window to belong to.
func (s *wailsShell) PickPath(folder bool) (string, error) {
	d := s.app.Dialog.OpenFile().
		CanChooseDirectories(folder).
		CanChooseFiles(!folder).
		CanCreateDirectories(folder)
	if folder {
		d = d.SetTitle("Choose a folder to share with Ourchive")
	} else {
		d = d.SetTitle("Choose a file to reference in Ourchive")
	}
	if s.window != nil {
		d = d.AttachToWindow(s.window)
	}
	return dialogResult(d.PromptForSingleSelection())
}

// dialogResult turns Wails' "cancelled by user" error into the empty path that means cancelled.
// Wails doesn't export that error, so it's matched by its text.
func dialogResult(path string, err error) (string, error) {
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "cancelled by user") {
		return "", nil
	}
	return path, err
}

func (s *wailsShell) Notify(title, body string) {
	if s.notifier == nil {
		return
	}
	id := make([]byte, 8)
	_, _ = rand.Read(id)
	if err := s.notifier.SendNotification(notifications.NotificationOptions{
		ID:    "ourchive-" + hex.EncodeToString(id),
		Title: title,
		Body:  body,
	}); err != nil {
		log.Printf("notification failed: %v", err)
	}
}

func (s *wailsShell) ShowWindow() {
	if s.window == nil {
		return
	}
	s.window.Show()
	s.window.Restore()
	s.window.Focus()
	flashUntilFocused(s.window)
}
