// Package usage counts this device's traffic per hub and direction (design §12), and splits a
// device-wide bandwidth cap across hubs. The service will own one Meter, the app shows "this
// device across all its hubs" from it, and hubs only ever see their own share.
package usage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Direction is up (this device serving) or down (this device receiving).
type Direction string

const (
	Up   Direction = "up"
	Down Direction = "down"
)

// Totals are bytes and finished transfers in each direction.
type Totals struct {
	UpBytes       int64 `json:"up_bytes"`
	DownBytes     int64 `json:"down_bytes"`
	UpTransfers   int64 `json:"up_transfers"`
	DownTransfers int64 `json:"down_transfers"`
}

func (t *Totals) add(o Totals) {
	t.UpBytes += o.UpBytes
	t.DownBytes += o.DownBytes
	t.UpTransfers += o.UpTransfers
	t.DownTransfers += o.DownTransfers
}

// Meter keeps per-day, per-hub totals. It is safe for concurrent use.
type Meter struct {
	mu   sync.Mutex
	days map[string]map[string]*Totals // "2006-01-02" (UTC) -> hub URL -> totals
	now  func() time.Time
}

// NewMeter returns an empty meter.
func NewMeter() *Meter { return &Meter{days: map[string]map[string]*Totals{}, now: time.Now} }

func (m *Meter) bucket(hub string) *Totals {
	day := m.now().UTC().Format("2006-01-02")
	hubs := m.days[day]
	if hubs == nil {
		hubs = map[string]*Totals{}
		m.days[day] = hubs
	}
	t := hubs[hub]
	if t == nil {
		t = &Totals{}
		hubs[hub] = t
	}
	return t
}

// AddBytes records n bytes moved for hub.
func (m *Meter) AddBytes(hub string, dir Direction, n int64) {
	if n <= 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.bucket(hub)
	if dir == Up {
		t.UpBytes += n
	} else {
		t.DownBytes += n
	}
}

// AddTransfer records one finished transfer for hub.
func (m *Meter) AddTransfer(hub string, dir Direction) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.bucket(hub)
	if dir == Up {
		t.UpTransfers++
	} else {
		t.DownTransfers++
	}
}

// Since sums every hub's totals from the UTC day of from onwards.
func (m *Meter) Since(from time.Time) map[string]Totals {
	first := from.UTC().Format("2006-01-02")
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]Totals{}
	for day, hubs := range m.days {
		if day < first {
			continue
		}
		for hub, t := range hubs {
			sum := out[hub]
			sum.add(*t)
			out[hub] = sum
		}
	}
	return out
}

type fileFormat struct {
	Days map[string]map[string]*Totals `json:"days"`
}

// Save writes the meter to path (atomically), keeping the last keepDays days.
func (m *Meter) Save(path string, keepDays int) error {
	m.mu.Lock()
	cut := m.now().UTC().AddDate(0, 0, -keepDays).Format("2006-01-02")
	days := make([]string, 0, len(m.days))
	for d := range m.days {
		days = append(days, d)
	}
	sort.Strings(days)
	for _, d := range days {
		if d < cut {
			delete(m.days, d)
		}
	}
	b, err := json.Marshal(fileFormat{Days: m.days})
	m.mu.Unlock()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Load reads a meter saved by Save. A missing file gives an empty meter.
func Load(path string) (*Meter, error) {
	m := NewMeter()
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	var f fileFormat
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	if f.Days != nil {
		m.days = f.Days
	}
	return m, nil
}

// SplitCap divides a device-wide upload cap (Mbps, 0 = unlimited) between the active hubs. Each
// hub gets an equal share, but never more than its own cap (hubCaps, 0 or absent = none); what a
// capped hub can't use goes to the others. With no device cap, each hub just gets its own cap.
func SplitCap(deviceCap int, hubCaps map[string]int, active []string) map[string]int {
	out := make(map[string]int, len(active))
	if deviceCap <= 0 {
		for _, h := range active {
			out[h] = hubCaps[h]
		}
		return out
	}
	remaining := deviceCap
	open := append([]string(nil), active...)
	sort.Strings(open)
	for len(open) > 0 {
		share := remaining / len(open)
		var next []string
		capped := false
		for _, h := range open {
			if c := hubCaps[h]; c > 0 && c <= share {
				out[h] = c
				remaining -= c
				capped = true
			} else {
				next = append(next, h)
			}
		}
		if !capped {
			for i, h := range next {
				out[h] = share
				if i < remaining-share*len(next) { // hand out the remainder one by one
					out[h]++
				}
			}
			return out
		}
		open = next
	}
	return out
}
