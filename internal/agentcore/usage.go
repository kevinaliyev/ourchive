package agentcore

import (
	"log"
	"sync"
	"time"

	"github.com/ourchive/ourchive/internal/usage"
	"github.com/ourchive/ourchive/internal/vfs"
	"github.com/ourchive/ourchive/pkg/protocol"
)

// usageKeepDays is how much per-day history usage.json keeps.
const usageKeepDays = 90

// The process-wide per-hub, per-day traffic meter (design §12). It lives in memory unless
// EnableUsageFile is called, so tests and one-off commands never write to the user's folders.
var (
	usageMu       sync.Mutex
	usageMeter    = usage.NewMeter()
	usageFile     string
	usageLastSave time.Time
)

// EnableUsageFile loads earlier totals from path and saves to it from then on (at most once a
// minute). `ourchive-agent run` and the desktop app call it with a file beside their config.
func EnableUsageFile(path string) {
	m, err := usage.Load(path)
	if err != nil {
		log.Printf("usage: starting fresh, could not read %s: %v", path, err)
		m = usage.NewMeter()
	}
	usageMu.Lock()
	usageMeter, usageFile = m, path
	usageMu.Unlock()
}

// usageTracker turns one connection's running byte counts into per-day totals for its hub.
type usageTracker struct {
	hub              string
	mu               sync.Mutex // hello, heartbeats and config acks may send manifests concurrently
	lastUp, lastDown int64
}

// record adds what moved since the last call and returns the totals to report to the hub.
func (t *usageTracker) record(m *vfs.TrafficMeter) *protocol.UsageReport {
	t.mu.Lock()
	up, down := m.Totals()
	du, dd := up-t.lastUp, down-t.lastDown
	t.lastUp, t.lastDown = up, down
	t.mu.Unlock()

	usageMu.Lock()
	meter := usageMeter
	usageMu.Unlock()
	if du > 0 {
		meter.AddBytes(t.hub, usage.Up, du)
	}
	if dd > 0 {
		meter.AddBytes(t.hub, usage.Down, dd)
	}
	saveUsageSoon(meter)

	now := time.Now().UTC()
	today := meter.Since(now)[t.hub]
	month := meter.Since(now.AddDate(0, 0, -29))[t.hub]
	return &protocol.UsageReport{
		TodayUpBytes: today.UpBytes, TodayDownBytes: today.DownBytes,
		MonthUpBytes: month.UpBytes, MonthDownBytes: month.DownBytes,
	}
}

// saveUsageSoon writes usage.json if it's enabled and a minute has passed since the last save.
func saveUsageSoon(meter *usage.Meter) {
	usageMu.Lock()
	path := usageFile
	due := path != "" && time.Since(usageLastSave) >= time.Minute
	if due {
		usageLastSave = time.Now()
	}
	usageMu.Unlock()
	if !due {
		return
	}
	if err := meter.Save(path, usageKeepDays); err != nil {
		log.Printf("usage: could not save %s: %v", path, err)
	}
}
