// Package prefs reads and writes the app's preferences.toml (identity design
// §6, D9). The app and the file stay in step both ways: changes made in the
// app are written back with the file's comments and layout kept, and edits
// made in the file are picked up while the app runs. The file never holds
// secrets.
//
// Only the small TOML subset the file needs is supported: [section] headers,
// key = "string" lines (bare words are accepted too) and # comments.
package prefs

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Preferences are the settings the file holds.
type Preferences struct {
	// JoinIdentity answers the join prompt (D8): ask | profile | separate.
	JoinIdentity string `json:"join_identity"`
	// IdentityLocation is where the master key lives on this device (D5): device | offline.
	IdentityLocation string `json:"identity_location"`
	// KeepUnlocked is the answer to "keep unlocked on this device?" (D7): ask | yes | no.
	KeepUnlocked string `json:"keep_unlocked"`
	// MissingGrace is how long before removing a missing folder is even proposed, e.g. "7d".
	MissingGrace string `json:"missing_grace"`
	// UploadCapMbps caps this device's uploads across all hubs (design §12), split between the
	// hubs it's serving; "0" is no cap.
	UploadCapMbps string `json:"upload_cap_mbps"`
}

// UploadCap returns UploadCapMbps as a number (0 when unset or invalid).
func (p Preferences) UploadCap() int {
	n, err := strconv.Atoi(strings.TrimSpace(p.UploadCapMbps))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// Grace returns MissingGrace as a duration: how long a share must be missing or unavailable
// before removing it is even proposed. The default (7 days) when unset or invalid.
func (p Preferences) Grace() time.Duration {
	if d, err := ParseGrace(p.MissingGrace); err == nil && d > 0 {
		return d
	}
	d, _ := ParseGrace(Defaults.MissingGrace)
	return d
}

// Defaults are used for anything missing or invalid in the file.
var Defaults = Preferences{JoinIdentity: "ask", IdentityLocation: "device", KeepUnlocked: "ask", MissingGrace: "7d", UploadCapMbps: "0"}

// Keys, as section.key, in file order.
const (
	KeyJoinIdentity     = "join.identity"
	KeyIdentityLocation = "identity.location"
	KeyKeepUnlocked     = "security.keep_unlocked"
	KeyMissingGrace     = "hosts.missing_grace"
	KeyUploadCap        = "hosts.upload_cap_mbps"
)

var keyOrder = []string{KeyJoinIdentity, KeyIdentityLocation, KeyKeepUnlocked, KeyMissingGrace, KeyUploadCap}

var choices = map[string][]string{
	KeyJoinIdentity:     {"ask", "profile", "separate"},
	KeyIdentityLocation: {"device", "offline"},
	KeyKeepUnlocked:     {"ask", "yes", "no"},
}

var comments = map[string]string{
	KeyJoinIdentity:     "ask | profile | separate",
	KeyIdentityLocation: "device | offline   (per device)",
	KeyKeepUnlocked:     "ask | yes | no     (per device; \"ask\" until answered)",
	KeyMissingGrace:     "how long before a removal is even proposed",
	KeyUploadCap:        "this device's upload cap in Mbps, split across hubs (0 = none)",
}

const fileHeader = `# ourchive preferences. The app keeps this file and its own settings in step:
# edit either one. This file never holds passwords or keys.
`

// DefaultPath is %APPDATA%\Ourchive\preferences.toml on Windows,
// ~/Library/Application Support/Ourchive on macOS and ~/.config/ourchive elsewhere.
func DefaultPath() string {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		dir = "."
	}
	name := "Ourchive"
	if runtime.GOOS != "windows" && runtime.GOOS != "darwin" {
		name = "ourchive"
	}
	return filepath.Join(dir, name, "preferences.toml")
}

// Validate checks one value for a key.
func Validate(key, value string) error {
	if opts, ok := choices[key]; ok {
		for _, o := range opts {
			if value == o {
				return nil
			}
		}
		return fmt.Errorf("%s must be one of %s", key, strings.Join(opts, ", "))
	}
	if key == KeyMissingGrace {
		if _, err := ParseGrace(value); err != nil {
			return err
		}
		return nil
	}
	if key == KeyUploadCap {
		if n, err := strconv.Atoi(strings.TrimSpace(value)); err != nil || n < 0 || n > 100_000 {
			return fmt.Errorf("%s must be a whole number of Mbps (0 for no cap)", KeyUploadCap)
		}
		return nil
	}
	return fmt.Errorf("unknown preference %q", key)
}

var graceRe = regexp.MustCompile(`^(\d+)\s*([dhm])$`)

// ParseGrace reads durations like "7d", "12h", "30m" or Go durations like "36h".
func ParseGrace(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if m := graceRe.FindStringSubmatch(s); m != nil {
		n, _ := strconv.Atoi(m[1])
		unit := map[string]time.Duration{"d": 24 * time.Hour, "h": time.Hour, "m": time.Minute}[m[2]]
		return time.Duration(n) * unit, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("%s must be a duration like 7d or 12h", KeyMissingGrace)
	}
	return d, nil
}

func (p *Preferences) field(key string) *string {
	switch key {
	case KeyJoinIdentity:
		return &p.JoinIdentity
	case KeyIdentityLocation:
		return &p.IdentityLocation
	case KeyKeepUnlocked:
		return &p.KeepUnlocked
	case KeyMissingGrace:
		return &p.MissingGrace
	case KeyUploadCap:
		return &p.UploadCapMbps
	}
	return nil
}

// Get returns the value of a key.
func (p Preferences) Get(key string) string {
	if f := p.field(key); f != nil {
		return *f
	}
	return ""
}

// Store is preferences.toml plus what was last read from it.
type Store struct {
	path string
	logf func(format string, args ...any)

	mu      sync.Mutex
	cur     Preferences
	modTime time.Time
	size    int64
}

// Open reads path, creating it with defaults and explanatory comments if it
// doesn't exist. Problems in the file are logged and the defaults used.
func Open(path string, logf func(format string, args ...any)) (*Store, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	s := &Store{path: path, logf: logf, cur: Defaults}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		if err := s.write(defaultFile()); err != nil {
			return nil, err
		}
	}
	if _, err := s.reload(); err != nil {
		return nil, err
	}
	return s, nil
}

// Path is the file's location.
func (s *Store) Path() string { return s.path }

// Get returns the current preferences.
func (s *Store) Get() Preferences {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cur
}

// Set changes one preference and writes it back to the file, keeping the
// rest of the file (comments, order, unknown lines) as it is.
func (s *Store) Set(key, value string) (Preferences, error) {
	value = strings.TrimSpace(value)
	if err := Validate(key, value); err != nil {
		return s.Get(), err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := os.ReadFile(s.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return s.cur, err
	}
	if errors.Is(err, os.ErrNotExist) {
		data = []byte(defaultFile())
	}
	if err := s.write(setLine(string(data), key, value)); err != nil {
		return s.cur, err
	}
	p, err := s.reloadLocked()
	return p, err
}

// Watch polls the file and calls onChange after it changes on disk. It
// returns when ctx ends. Polling keeps this free of platform watch APIs; the
// file is tiny.
func (s *Store) Watch(ctx context.Context, interval time.Duration, onChange func(Preferences)) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			changed, err := s.reload()
			if err != nil {
				s.logf("preferences: %v", err)
				continue
			}
			if changed && onChange != nil {
				onChange(s.Get())
			}
		}
	}
}

// reload re-reads the file if its size or modification time changed.
func (s *Store) reload() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	info, err := os.Stat(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil // keep the last values; Set recreates the file
		}
		return false, err
	}
	if info.ModTime().Equal(s.modTime) && info.Size() == s.size {
		return false, nil
	}
	before := s.cur
	if _, err := s.reloadLocked(); err != nil {
		return false, err
	}
	return s.cur != before, nil
}

func (s *Store) reloadLocked() (Preferences, error) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		return s.cur, err
	}
	if info, err := os.Stat(s.path); err == nil {
		s.modTime, s.size = info.ModTime(), info.Size()
	}
	p, warnings := Parse(string(data))
	for _, w := range warnings {
		s.logf("preferences: %s", w)
	}
	s.cur = p
	return p, nil
}

func (s *Store) write(content string) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".preferences-*.toml")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.WriteString(content); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, s.path)
}

func defaultFile() string {
	var b strings.Builder
	b.WriteString(fileHeader)
	section := ""
	for _, key := range keyOrder {
		sec, name := splitKey(key)
		if sec != section {
			b.WriteString("\n[" + sec + "]\n")
			section = sec
		}
		fmt.Fprintf(&b, "%s = %s  # %s\n", name, strconv.Quote(Defaults.Get(key)), comments[key])
	}
	return b.String()
}

func splitKey(key string) (section, name string) {
	i := strings.IndexByte(key, '.')
	return key[:i], key[i+1:]
}

type line struct {
	section, key, value string // key is "" for non key lines
	comment             string // trailing "# …", with its leading spaces
}

var (
	sectionRe = regexp.MustCompile(`^\s*\[\s*([A-Za-z0-9_-]+)\s*\]\s*(#.*)?$`)
	keyRe     = regexp.MustCompile(`^\s*([A-Za-z0-9_-]+)\s*=\s*(.*)$`)
)

// parseValue reads a quoted or bare value and whatever comment follows it.
func parseValue(rest string) (value, comment string, err error) {
	rest = strings.TrimRight(rest, " \t\r")
	if strings.HasPrefix(rest, `"`) {
		end := -1
		for i := 1; i < len(rest); i++ {
			if rest[i] == '\\' {
				i++
				continue
			}
			if rest[i] == '"' {
				end = i
				break
			}
		}
		if end < 0 {
			return "", "", errors.New("unterminated string")
		}
		v, uerr := strconv.Unquote(rest[:end+1])
		if uerr != nil {
			return "", "", uerr
		}
		after := rest[end+1:]
		if t := strings.TrimSpace(after); t != "" && !strings.HasPrefix(t, "#") {
			return "", "", errors.New("unexpected text after value")
		}
		return v, after, nil
	}
	if i := strings.IndexByte(rest, '#'); i >= 0 {
		return strings.TrimSpace(rest[:i]), "  " + rest[i:], nil
	}
	return strings.TrimSpace(rest), "", nil
}

func scan(content string, visit func(i int, l line, raw string)) {
	section := ""
	sc := bufio.NewScanner(strings.NewReader(content))
	i := 0
	for sc.Scan() {
		raw := sc.Text()
		l := line{section: section}
		if m := sectionRe.FindStringSubmatch(raw); m != nil {
			section = m[1]
			l.section = section
		} else if m := keyRe.FindStringSubmatch(raw); m != nil {
			l.key = m[1]
			l.value = m[2]
		}
		visit(i, l, raw)
		i++
	}
}

// Parse reads preferences from file content. Unknown keys and invalid
// values produce warnings and leave the default in place.
func Parse(content string) (Preferences, []string) {
	p := Defaults
	var warnings []string
	scan(content, func(i int, l line, raw string) {
		t := strings.TrimSpace(raw)
		if l.key == "" {
			if t != "" && !strings.HasPrefix(t, "#") && !sectionRe.MatchString(raw) {
				warnings = append(warnings, fmt.Sprintf("line %d: can't read %q", i+1, t))
			}
			return
		}
		full := l.section + "." + l.key
		v, _, err := parseValue(l.value)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("line %d: %s: %v", i+1, full, err))
			return
		}
		f := p.field(full)
		if f == nil {
			warnings = append(warnings, fmt.Sprintf("line %d: unknown preference %q (ignored)", i+1, full))
			return
		}
		if err := Validate(full, v); err != nil {
			warnings = append(warnings, fmt.Sprintf("line %d: %v (using %q)", i+1, err, *f))
			return
		}
		*f = v
	})
	return p, warnings
}

// setLine rewrites the line for key, keeping its comment, or adds it to its
// section (creating the section at the end if needed).
func setLine(content, key, value string) string {
	section, name := splitKey(key)
	lines := strings.Split(strings.TrimRight(content, "\n"), "\n")
	quoted := strconv.Quote(value)
	found, sectionEnd, inSection := -1, -1, false
	scan(content, func(i int, l line, raw string) {
		if sectionRe.MatchString(raw) {
			inSection = l.section == section
			if inSection {
				sectionEnd = i
			}
			return
		}
		if inSection {
			if strings.TrimSpace(raw) != "" {
				sectionEnd = i
			}
			if l.key == name && found < 0 {
				found = i
			}
		}
	})
	switch {
	case found >= 0:
		m := keyRe.FindStringSubmatch(lines[found])
		_, comment, err := parseValue(m[2])
		if err != nil {
			comment = ""
		}
		indent := lines[found][:len(lines[found])-len(strings.TrimLeft(lines[found], " \t"))]
		lines[found] = indent + name + " = " + quoted + comment
	case sectionEnd >= 0:
		newLine := fmt.Sprintf("%s = %s  # %s", name, quoted, comments[key])
		lines = append(lines[:sectionEnd+1], append([]string{newLine}, lines[sectionEnd+1:]...)...)
	default:
		lines = append(lines, "", "["+section+"]", fmt.Sprintf("%s = %s  # %s", name, quoted, comments[key]))
	}
	return strings.Join(lines, "\n") + "\n"
}
