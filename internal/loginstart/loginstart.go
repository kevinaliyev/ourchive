// Package loginstart registers a program to start when the user logs in, per user and without
// admin rights (design §10): a Run key value on Windows, a LaunchAgent on macOS, and a
// `systemd --user` unit on Linux (an XDG autostart entry where there is no systemd).
//
// The desktop app uses it to start its background service (`ourchive --service`) at login.
package loginstart

import (
	"errors"
	"strings"
)

// Entry is one login item.
type Entry struct {
	// Name is the Run key value on Windows ("Ourchive").
	Name string
	// Label is the LaunchAgent label on macOS ("com.ourchive.service").
	Label string
	// Unit is the systemd user unit and autostart file name on Linux, without an extension
	// ("ourchive").
	Unit string
	// Description is shown by systemd and autostart.
	Description string
	// Exe is the absolute path of the program to start.
	Exe string
	// Args follow Exe.
	Args []string
	// Legacy marks arguments of older login items for the same program that Enable replaces
	// and Disable removes ("--background", the window started in the tray).
	Legacy []string
}

func (e Entry) check() error {
	if e.Exe == "" || e.Name == "" || e.Label == "" || e.Unit == "" {
		return errors.New("loginstart: Exe, Name, Label and Unit are required")
	}
	for _, s := range append([]string{e.Name, e.Label, e.Unit}, e.Args...) {
		if strings.ContainsAny(s, "\x00\r\n") {
			return errors.New("loginstart: names and arguments can't contain line breaks")
		}
	}
	return nil
}

// Enable registers e to start at login, replacing older items of the same program (Legacy).
// It doesn't start it now.
func Enable(e Entry) error {
	if err := e.check(); err != nil {
		return err
	}
	return enable(e)
}

// Disable removes e and any older item of the same program.
func Disable(e Entry) error {
	if err := e.check(); err != nil {
		return err
	}
	return disable(e)
}

// Enabled reports whether e is registered as it would be by Enable.
func Enabled(e Entry) (bool, error) {
	if err := e.check(); err != nil {
		return false, err
	}
	return enabled(e)
}

// MigrateLegacy replaces an older login item of the same program (one with a Legacy argument)
// with e, and reports whether it found one. With none, it changes nothing: Start at login stays
// off when it was off.
func MigrateLegacy(e Entry) (bool, error) {
	if err := e.check(); err != nil {
		return false, err
	}
	found, err := hasLegacy(e)
	if err != nil || !found {
		return false, err
	}
	return true, enable(e)
}

// hasArg reports whether args holds any of want.
func hasArg(args []string, want []string) bool {
	for _, a := range args {
		for _, w := range want {
			if a == w {
				return true
			}
		}
	}
	return false
}
