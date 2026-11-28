package prefs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOpenCreatesDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Ourchive", "preferences.toml")
	s, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.Get() != Defaults {
		t.Fatalf("defaults = %+v", s.Get())
	}
	data, _ := os.ReadFile(path)
	for _, want := range []string{"[join]", `identity = "ask"  # ask | profile | separate`, "[security]", `keep_unlocked = "ask"`, `missing_grace = "7d"`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("default file lacks %q:\n%s", want, data)
		}
	}
	if p, w := Parse(string(data)); p != Defaults || len(w) != 0 {
		t.Fatalf("default file parses to %+v, %v", p, w)
	}
}

func TestParse(t *testing.T) {
	p, warnings := Parse(`
# my notes
[join]
identity = separate   # bare word
[security]
keep_unlocked = "maybe"
[hosts]
missing_grace = "36h"
[colors]
theme = "dark"
garbage line
`)
	if p.JoinIdentity != "separate" || p.KeepUnlocked != "ask" || p.MissingGrace != "36h" {
		t.Fatalf("parsed = %+v", p)
	}
	if len(warnings) != 3 {
		t.Fatalf("warnings = %q", warnings)
	}
}

func TestSetKeepsComments(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.toml")
	orig := `# top comment
[security]
# about this one
keep_unlocked = "ask"   # my own note

[join]
identity = "ask"
`
	if err := os.WriteFile(path, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Set(KeyKeepUnlocked, "yes"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Set(KeyMissingGrace, "14d"); err != nil { // section doesn't exist yet
		t.Fatal(err)
	}
	if _, err := s.Set(KeyIdentityLocation, "offline"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Set(KeyKeepUnlocked, "sometimes"); err == nil {
		t.Fatal("invalid value accepted")
	}
	data, _ := os.ReadFile(path)
	got := string(data)
	for _, want := range []string{"# top comment", "# about this one", `keep_unlocked = "yes"   # my own note`, "[hosts]", `missing_grace = "14d"`, `location = "offline"`} {
		if !strings.Contains(got, want) {
			t.Errorf("file lacks %q:\n%s", want, got)
		}
	}
	p := s.Get()
	if p.KeepUnlocked != "yes" || p.MissingGrace != "14d" || p.IdentityLocation != "offline" || p.JoinIdentity != "ask" {
		t.Fatalf("after set = %+v", p)
	}
}

func TestWatchPicksUpEdits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.toml")
	s, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan Preferences, 1)
	go s.Watch(ctx, 10*time.Millisecond, func(p Preferences) { got <- p })

	data, _ := os.ReadFile(path)
	edited := strings.Replace(string(data), `identity = "ask"`, `identity = "profile"`, 1)
	time.Sleep(20 * time.Millisecond)
	if err := os.WriteFile(path, []byte(edited+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case p := <-got:
		if p.JoinIdentity != "profile" {
			t.Fatalf("watched = %+v", p)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("edit not noticed")
	}
}

func TestParseGrace(t *testing.T) {
	for in, want := range map[string]time.Duration{"7d": 7 * 24 * time.Hour, "12h": 12 * time.Hour, "30m": 30 * time.Minute, "1h30m": 90 * time.Minute} {
		if d, err := ParseGrace(in); err != nil || d != want {
			t.Errorf("%s = %v, %v", in, d, err)
		}
	}
	if _, err := ParseGrace("soon"); err == nil {
		t.Error("bad duration accepted")
	}
}
