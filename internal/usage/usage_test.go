package usage

import (
	"path/filepath"
	"testing"
	"time"
)

func TestMeterCountsPerHubAndDay(t *testing.T) {
	m := NewMeter()
	day1 := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return day1 }
	m.AddBytes("https://a.example", Up, 100)
	m.AddTransfer("https://a.example", Up)
	m.AddBytes("https://b.example", Down, 50)
	m.now = func() time.Time { return day1.Add(24 * time.Hour) }
	m.AddBytes("https://a.example", Up, 10)

	all := m.Since(day1)
	if a := all["https://a.example"]; a.UpBytes != 110 || a.UpTransfers != 1 {
		t.Fatalf("a since day 1 = %+v", a)
	}
	if b := all["https://b.example"]; b.DownBytes != 50 {
		t.Fatalf("b since day 1 = %+v", b)
	}
	if a := m.Since(day1.Add(24 * time.Hour))["https://a.example"]; a.UpBytes != 10 {
		t.Fatalf("a since day 2 = %+v", a)
	}

	path := filepath.Join(t.TempDir(), "usage.json")
	if err := m.Save(path, 1); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := loaded.Since(day1)["https://a.example"].UpBytes; got != 110 {
		t.Fatalf("after reload: %d", got)
	}
}

func TestSplitCap(t *testing.T) {
	hubs := []string{"a", "b", "c"}
	cases := []struct {
		name   string
		device int
		caps   map[string]int
		want   map[string]int
	}{
		{"no device cap keeps hub caps", 0, map[string]int{"a": 5}, map[string]int{"a": 5, "b": 0, "c": 0}},
		{"equal split", 90, nil, map[string]int{"a": 30, "b": 30, "c": 30}},
		{"capped hub gives the rest away", 90, map[string]int{"a": 10}, map[string]int{"a": 10, "b": 40, "c": 40}},
		{"remainder handed out", 10, nil, map[string]int{"a": 4, "b": 3, "c": 3}},
		{"hub cap above share is ignored", 30, map[string]int{"b": 50}, map[string]int{"a": 10, "b": 10, "c": 10}},
	}
	for _, c := range cases {
		got := SplitCap(c.device, c.caps, hubs)
		for h, w := range c.want {
			if got[h] != w {
				t.Errorf("%s: %s = %d, want %d (all %v)", c.name, h, got[h], w, got)
			}
		}
	}
}
