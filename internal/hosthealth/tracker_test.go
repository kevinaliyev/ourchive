package hosthealth

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func openTestTracker(t *testing.T, dir string, c *clock) *Tracker {
	t.Helper()
	l, err := OpenLog(filepath.Join(dir, "logs", "host-health.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	tr, err := OpenTracker(filepath.Join(dir, "host-health.json"), l)
	if err != nil {
		t.Fatal(err)
	}
	tr.Now = c.now
	return tr
}

// TestUnpluggedDriveKeepsItsSince: an unplugged drive is unavailable since the first heartbeat
// that saw it, across heartbeats and restarts; removal is offered only after the grace; the
// change is logged; plugging it back in clears it.
func TestUnpluggedDriveKeepsItsSince(t *testing.T) {
	dir := t.TempDir()
	c := &clock{t: time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)}
	tr := openTestTracker(t, dir, c)
	hub := "https://hub.example"
	share := func(st Status) []ShareCheck {
		return []ShareCheck{{ID: "m1", Name: "Media", Kind: KindFolder, Path: `E:\Media`, Result: Result{Status: st, VolumeID: "vol1"}}}
	}
	tr.ObserveShares(hub, share(StatusOK))
	if tr.ShareVolume(hub, "m1") != "vol1" {
		t.Fatal("the marker's volume wasn't remembered")
	}

	c.t = c.t.Add(time.Hour)
	unplugged := c.t
	got := tr.ObserveShares(hub, share(StatusUnavailable))
	if got["m1"].Status != StatusUnavailable {
		t.Fatalf("effective status: %+v", got["m1"])
	}
	c.t = c.t.Add(10 * time.Second)
	tr.ObserveShares(hub, share(StatusUnavailable))

	// A restart reads the record back with the same since.
	tr2 := openTestTracker(t, dir, c)
	s, ok := tr2.Share(hub, "m1")
	if !ok || s.Status != StatusUnavailable || !s.Since.Equal(unplugged) {
		t.Fatalf("after restart: %+v", s)
	}
	grace := 7 * 24 * time.Hour
	a := HubAbilities{Connected: true, HubActions: true}
	if acts := ShareActions(s, c.t, grace, a); contains(acts, ActionRemove) {
		t.Fatalf("removal offered right after unplugging: %v", acts)
	}
	if acts := ShareActions(s, unplugged.Add(grace), grace, a); !contains(acts, ActionRemove) {
		t.Fatalf("removal not offered after the grace: %v", acts)
	}
	if acts := ShareActions(s, unplugged.Add(grace), grace, HubAbilities{Connected: false, HubActions: true}); contains(acts, ActionRemove) || contains(acts, ActionRelink) {
		t.Fatalf("hub actions offered while the hub is offline: %v", acts)
	}

	c.t = c.t.Add(time.Hour)
	tr2.ObserveShares(hub, share(StatusOK))
	ev := tr2.Events(10)
	if len(ev) != 2 || ev[0].To != StatusOK || ev[0].From != StatusUnavailable || ev[1].To != StatusUnavailable || ev[1].Hub != hub {
		t.Fatalf("events (newest first): %+v", ev)
	}
}

func TestIgnoreLastsUntilTheStatusChanges(t *testing.T) {
	c := &clock{t: time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)}
	tr := openTestTracker(t, t.TempDir(), c)
	hub := "h"
	missing := []ShareCheck{{ID: "m1", Name: "Old", Kind: KindFolder, Path: "/x", Result: Result{Status: StatusMissing}}}
	tr.ObserveShares(hub, missing)
	if err := tr.SetIgnored(Target{Hub: hub, MountID: "m1"}, true); err != nil {
		t.Fatal(err)
	}
	s, _ := tr.Share(hub, "m1")
	if s.Ignored != StatusMissing || !contains(ShareActions(s, c.t, time.Hour, HubAbilities{}), ActionUnignore) {
		t.Fatalf("ignored: %+v", s)
	}
	tr.ObserveShares(hub, missing)
	if s, _ := tr.Share(hub, "m1"); s.Ignored != StatusMissing {
		t.Fatal("a heartbeat with the same status dropped the ignore")
	}
	tr.ObserveShares(hub, []ShareCheck{{ID: "m1", Name: "Old", Kind: KindFolder, Path: "/x", Result: Result{Status: StatusUnavailable}}})
	if s, _ := tr.Share(hub, "m1"); s.Ignored != "" {
		t.Fatal("a new status kept the old ignore")
	}
	if err := tr.SetIgnored(Target{Hub: hub, MountID: "nope"}, true); err != ErrUnknownTarget {
		t.Fatalf("unknown share: %v", err)
	}
}

func TestSharesNoLongerListedAreDropped(t *testing.T) {
	c := &clock{t: time.Now()}
	tr := openTestTracker(t, t.TempDir(), c)
	tr.ObserveShares("h", []ShareCheck{{ID: "m1", Name: "Gone", Path: "/a", Result: Result{Status: StatusMissing}}, {ID: "m2", Name: "Fine", Path: "/b", Result: Result{Status: StatusOK}}})
	tr.ObserveShares("h", []ShareCheck{{ID: "m2", Name: "Fine", Path: "/b", Result: Result{Status: StatusOK}}})
	if _, ok := tr.Share("h", "m1"); ok {
		t.Fatal("a share the hub dropped is still recorded")
	}
	if ev := tr.Events(1); len(ev) != 1 || ev[0].Kind != "removed" || ev[0].MountID != "m1" {
		t.Fatalf("events: %+v", ev)
	}
}

func TestFileChecks(t *testing.T) {
	root := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("clips/a.mp4", "original")
	if err := os.Mkdir(filepath.Join(root, "albums"), 0o755); err != nil {
		t.Fatal(err)
	}
	c := checker(OSProbe{})

	first := c.CheckFile(FileRef{Root: root, RelPath: "clips/a.mp4", Within: root})
	if first.Status != StatusOK || first.Current.FastHash == "" || first.Current.FileID == "" {
		t.Fatalf("first check: %+v", first)
	}
	if r := c.CheckFile(FileRef{Root: root, RelPath: "/clips/a.mp4", Within: root, Expect: first.Current}); r.Status != StatusOK {
		t.Fatalf("unchanged (leading slash): %+v", r)
	}
	if r := c.CheckFile(FileRef{Root: root, RelPath: "albums", IsDir: true, Within: root}); r.Status != StatusOK {
		t.Fatalf("folder: %+v", r)
	}
	if r := c.CheckFile(FileRef{Root: root, RelPath: "albums", Within: root}); r.Status != StatusReplaced {
		t.Fatalf("folder where a file was: %+v", r)
	}
	if r := c.CheckFile(FileRef{Root: root, RelPath: "../outside.txt", Within: root}); r.Status != StatusMissing || !strings.Contains(r.Detail, "inside the share") {
		t.Fatalf("path leaving the share: %+v", r)
	}

	write("clips/a.mp4", "edited!!")
	if r := c.CheckFile(FileRef{Root: root, RelPath: "clips/a.mp4", Within: root, Expect: first.Current}); r.Status != StatusChanged {
		t.Fatalf("edited: %+v", r)
	}

	// Renamed inside the share: moved where the OS can look a file up by ID, missing elsewhere.
	if err := os.Rename(filepath.Join(root, "clips", "a.mp4"), filepath.Join(root, "albums", "b.mp4")); err != nil {
		t.Fatal(err)
	}
	r := c.CheckFile(FileRef{Root: root, RelPath: "clips/a.mp4", Within: root, Expect: first.Current})
	if MovedLookupSupported {
		rel, inside := RelInside(root, r.NewPath)
		if r.Status != StatusMoved || !inside || rel != "albums/b.mp4" {
			t.Fatalf("moved (lookup by ID): %+v rel=%q", r, rel)
		}
	} else if r.Status != StatusMissing {
		t.Fatalf("moved without an ID lookup: %+v", r)
	}

	// With a lookup, a file that left its share isn't followed there.
	outside := filepath.Join(t.TempDir(), "elsewhere.mp4")
	c.FindByID = func(string, string) (string, error) { return outside, nil }
	if r := c.CheckFile(FileRef{Root: root, RelPath: "clips/a.mp4", Within: root, Expect: first.Current}); r.Status != StatusMissing {
		t.Fatalf("moved out of the share: %+v", r)
	}
	inside := filepath.Join(root, "albums", "b.mp4")
	c.FindByID = func(string, string) (string, error) { return inside, nil }
	if r := c.CheckFile(FileRef{Root: root, RelPath: "clips/a.mp4", Within: root, Expect: first.Current}); r.Status != StatusMoved || r.NewPath != inside {
		t.Fatalf("moved within the share (stubbed lookup): %+v", r)
	}
	if r := c.CheckFile(FileRef{Root: root, RelPath: "clips/a.mp4", Within: root}); r.Status != StatusMissing {
		t.Fatalf("no recorded ID, so no lookup: %+v", r)
	}
}

// TestFileBaselines: the hub's hash is the first baseline, a change stays flagged until accepted,
// and accepting makes the new contents the baseline.
func TestFileBaselines(t *testing.T) {
	c := &clock{t: time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)}
	tr := openTestTracker(t, t.TempDir(), c)
	hub := "h"
	tr.ObserveShares(hub, []ShareCheck{{ID: "m1", Name: "Clips", Path: "/clips", Result: Result{Status: StatusOK}}})
	if b := tr.FileBaseline(hub, "share:abc", "hubhash", 10); b.FastHash != "hubhash" {
		t.Fatalf("first baseline: %+v", b)
	}
	obs := func(st Status, cur Baseline) []FileObservation {
		return []FileObservation{{Ref: "share:abc", MountID: "m1", Path: "a.mp4", Label: "My clip",
			Expect: tr.FileBaseline(hub, "share:abc", "hubhash", 10), Result: FileResult{Status: st, Current: cur}}}
	}
	sum := tr.ObserveFiles(hub, obs(StatusChanged, Baseline{FastHash: "new", Size: 12, FileID: "f1"}), nil)
	if sum[StatusChanged] != 1 || !strings.Contains(sum.String(), "1 changed") {
		t.Fatalf("summary: %v", sum)
	}
	f, _ := tr.File(hub, "share:abc")
	if f.Status != StatusChanged || f.Baseline.FastHash != "hubhash" {
		t.Fatalf("changed file: %+v", f)
	}
	if acts := FileActions(f, HubAbilities{}); !contains(acts, ActionAccept) {
		t.Fatalf("file actions: %v", acts)
	}
	b, err := tr.AcceptChange(Target{Hub: hub, Ref: "share:abc"})
	if err != nil || b.FastHash != "new" {
		t.Fatalf("accept: %+v, %v", b, err)
	}
	if got := tr.FileBaseline(hub, "share:abc", "hubhash", 10); got.FastHash != "new" {
		t.Fatalf("baseline after accept: %+v", got)
	}
	// The hub dropped the link: the record goes too.
	tr.ObserveFiles(hub, nil, nil)
	if _, ok := tr.File(hub, "share:abc"); ok {
		t.Fatal("a reference the hub dropped is still recorded")
	}
	if tr.LastFileCheck(hub).IsZero() {
		t.Fatal("the pass time wasn't recorded")
	}
}

// TestSingleFileShareChange: a single-file share's "changed" comes from the file pass and shows as
// the share's status until accepted.
func TestSingleFileShareChange(t *testing.T) {
	c := &clock{t: time.Now().UTC()}
	tr := openTestTracker(t, t.TempDir(), c)
	hub := "h"
	ok := []ShareCheck{{ID: "f1", Name: "Notes", Kind: KindFile, Path: "/notes.txt", Result: Result{Status: StatusOK}}}
	tr.ObserveShares(hub, ok)
	tr.ObserveFiles(hub, nil, map[string]FileResult{"f1": {Status: StatusOK, Current: Baseline{FastHash: "h1", FileID: "i"}}})
	tr.ObserveFiles(hub, nil, map[string]FileResult{"f1": {Status: StatusChanged, Current: Baseline{FastHash: "h2", FileID: "i"}}})
	if got := tr.ObserveShares(hub, ok); got["f1"].Status != StatusChanged || got["f1"].Accept != "hash" {
		t.Fatalf("effective: %+v", got["f1"])
	}
	if _, err := tr.AcceptChange(Target{Hub: hub, MountID: "f1"}); err != nil {
		t.Fatal(err)
	}
	if got := tr.ObserveShares(hub, ok); got["f1"].Status != StatusOK {
		t.Fatalf("after accept: %+v", got["f1"])
	}
	if b := tr.ShareFileBaseline(hub, "f1"); b.FastHash != "h2" {
		t.Fatalf("baseline: %+v", b)
	}
}

func TestEventLogTrims(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host-health.jsonl")
	var sb strings.Builder
	for i := 0; i < 2*LogKeep+50; i++ {
		sb.WriteString(`{"at":"2026-11-29T00:00:00Z","kind":"check"}` + "\n")
	}
	if err := os.WriteFile(path, []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := OpenLog(path)
	if err != nil {
		t.Fatal(err)
	}
	ev, _ := l.Recent(10 * LogKeep)
	if len(ev) != LogKeep {
		t.Fatalf("kept %d events, want %d", len(ev), LogKeep)
	}
}

func TestDifferentDriveWithoutMarkerIsNotAdopted(t *testing.T) {
	folder := t.TempDir()
	m := Mount{ID: "m1", Kind: KindFolder, Path: folder, VolumeID: "old"}
	r := checker(fakeVolumes{id: "new", present: true}).CheckMount(m)
	if r.Status != StatusReplaced || r.NeedsMarker || r.Accept != "marker" {
		t.Fatalf("unmarked folder on another drive: %+v", r)
	}
	if r := checker(fakeVolumes{id: "old", present: true}).CheckMount(m); r.Status != StatusOK || !r.NeedsMarker {
		t.Fatalf("same drive: %+v", r)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
