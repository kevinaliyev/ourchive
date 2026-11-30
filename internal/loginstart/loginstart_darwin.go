//go:build darwin

package loginstart

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/ourchive/ourchive/internal/securestore"
)

// homeDir is the user's home folder. Tests point it elsewhere.
var homeDir = os.UserHomeDir

func agentsDir() (string, error) {
	home, err := homeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents"), nil
}

func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")
	return r.Replace(s)
}

// plist is the LaunchAgent: started at login (RunAtLoad), restarted after a crash but not after
// a clean exit (Quit), as an interactive process so the tray isn't throttled.
func plist(e Entry) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>` + xmlEscape(e.Label) + `</string>
  <key>ProgramArguments</key>
  <array>
`)
	for _, a := range append([]string{e.Exe}, e.Args...) {
		b.WriteString("    <string>" + xmlEscape(a) + "</string>\n")
	}
	b.WriteString(`  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key>
  <dict><key>SuccessfulExit</key><false/></dict>
  <key>ProcessType</key><string>Interactive</string>
</dict>
</plist>
`)
	return b.String()
}

// legacyPlists lists LaunchAgents that start e's program with a legacy argument.
func legacyPlists(e Entry) ([]string, error) {
	dir, err := agentsDir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".plist") || ent.Name() == e.Label+".plist" {
			continue
		}
		p := filepath.Join(dir, ent.Name())
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		s := string(data)
		if !strings.Contains(s, "<string>"+xmlEscape(e.Exe)+"</string>") {
			continue
		}
		for _, l := range e.Legacy {
			if strings.Contains(s, "<string>"+xmlEscape(l)+"</string>") {
				out = append(out, p)
				break
			}
		}
	}
	return out, nil
}

func enable(e Entry) error {
	dir, err := agentsDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	old, err := legacyPlists(e)
	if err != nil {
		return err
	}
	for _, p := range old {
		_ = os.Remove(p)
	}
	// Loaded at the next login. It isn't started now: the service already runs.
	if err := securestore.WriteFileAtomic(filepath.Join(dir, e.Label+".plist"), []byte(plist(e))); err != nil {
		return err
	}
	return os.Chmod(filepath.Join(dir, e.Label+".plist"), 0o644)
}

func disable(e Entry) error {
	dir, err := agentsDir()
	if err != nil {
		return err
	}
	old, err := legacyPlists(e)
	if err != nil {
		return err
	}
	// Only the files go: a service launchd started at this login keeps running until Quit.
	for _, p := range append(old, filepath.Join(dir, e.Label+".plist")) {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func enabled(e Entry) (bool, error) {
	dir, err := agentsDir()
	if err != nil {
		return false, err
	}
	data, err := os.ReadFile(filepath.Join(dir, e.Label+".plist"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return string(data) == plist(e), nil
}

func hasLegacy(e Entry) (bool, error) {
	old, err := legacyPlists(e)
	return len(old) > 0, err
}
