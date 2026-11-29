package agentcore

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/ourchive/ourchive/internal/usage"
	"github.com/ourchive/ourchive/internal/vfs"
)

// TestUsageTrackerCountsEachByteOnce: every manifest adds only what moved since the last one,
// per hub, and the totals survive a save and reload.
func TestUsageTrackerCountsEachByteOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	EnableUsageFile(path)
	t.Cleanup(func() {
		usageMu.Lock()
		usageMeter, usageFile, usageLastSave = usage.NewMeter(), "", time.Time{}
		usageMu.Unlock()
	})

	meterA, meterB := vfs.NewTrafficMeter(), vfs.NewTrafficMeter()
	a := &usageTracker{hub: "https://a.example"}
	b := &usageTracker{hub: "https://b.example"}

	meterA.AddUpload(1000)
	meterA.AddDownload(50)
	if r := a.record(meterA); r.TodayUpBytes != 1000 || r.TodayDownBytes != 50 || r.MonthUpBytes != 1000 {
		t.Fatalf("first report: %+v", r)
	}
	// Nothing new moved: the same totals, not double.
	if r := a.record(meterA); r.TodayUpBytes != 1000 {
		t.Fatalf("repeat report: %+v", r)
	}
	meterA.AddUpload(500)
	meterB.AddUpload(7)
	if r := a.record(meterA); r.TodayUpBytes != 1500 {
		t.Fatalf("after more traffic: %+v", r)
	}
	if r := b.record(meterB); r.TodayUpBytes != 7 || r.TodayDownBytes != 0 {
		t.Fatalf("other hub: %+v", r)
	}

	// The first record saved the file; save once more and reload.
	usageMu.Lock()
	m := usageMeter
	usageMu.Unlock()
	if err := m.Save(path, usageKeepDays); err != nil {
		t.Fatal(err)
	}
	re, err := usage.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := re.Since(time.Now())["https://a.example"]; got.UpBytes != 1500 || got.DownBytes != 50 {
		t.Fatalf("reloaded totals: %+v", got)
	}
}
