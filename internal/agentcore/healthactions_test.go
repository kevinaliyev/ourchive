package agentcore

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ourchive/ourchive/internal/hosthealth"
	"github.com/ourchive/ourchive/internal/hostservice"
	"github.com/ourchive/ourchive/pkg/protocol"
)

// The service serves the Host health page from the Runner.
var _ hostservice.HealthEngine = (*Runner)(nil)

// fakeHub answers a hubLink the way a phase-6 hub does and records what it was sent.
type fakeHub struct {
	mu      sync.Mutex
	link    *hubLink
	refs    []protocol.FileRef
	fail    string
	actions []protocol.MountAction
	files   []protocol.FileHealth
	asked   int
}

func (f *fakeHub) send(env protocol.ControlEnvelope) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch env.Type {
	case protocol.ControlRefsRequest:
		f.asked++
		reply := protocol.ControlEnvelope{Type: protocol.ControlRefs, ID: env.ID, Refs: append([]protocol.FileRef(nil), f.refs...)}
		go f.link.deliver(reply)
	case protocol.ControlMountAction:
		f.actions = append(f.actions, *env.Action)
		go f.link.deliver(protocol.ControlEnvelope{Type: protocol.ControlActionResult, ID: env.ID, Error: f.fail})
	case protocol.ControlFileHealth:
		f.files = append(f.files, env.Files...)
	}
	return nil
}

func (f *fakeHub) sent() ([]protocol.MountAction, []protocol.FileHealth) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]protocol.MountAction(nil), f.actions...), append([]protocol.FileHealth(nil), f.files...)
}

// switchableVolume is the real filesystem with a drive that can be unplugged.
type switchableVolume struct {
	hosthealth.OSProbe
	mu      sync.Mutex
	present bool
}

func (s *switchableVolume) Volume(path string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.present {
		return "", false
	}
	return s.OSProbe.Volume(path)
}

func (s *switchableVolume) plug(on bool) {
	s.mu.Lock()
	s.present = on
	s.mu.Unlock()
}

type healthRig struct {
	r       *Runner
	hub     string
	cfgPath string
	fh      *fakeHub
	link    *hubLink
	vol     *switchableVolume
	tracker *hosthealth.Tracker
}

// newHealthRig is a Runner with one hub, a fake phase-6 hub on its link, a drive that can be
// unplugged and a fresh host-health record with an event log.
func newHealthRig(t *testing.T, control int) *healthRig {
	t.Helper()
	dir := t.TempDir()
	base := "https://health-" + strings.ToLower(strings.NewReplacer("/", "-", "_", "-").Replace(t.Name())) + ".example"
	cfgPath := writeTestConfig(t, dir, base)
	r := newTestRunner(t, []string{cfgPath}, 1)
	hub := NormalizeHubURL(base)

	l, err := hosthealth.OpenLog(filepath.Join(dir, "logs", "host-health.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	tr, err := hosthealth.OpenTracker(filepath.Join(dir, "host-health.json"), l)
	if err != nil {
		t.Fatal(err)
	}
	healthMu.Lock()
	oldTracker := healthRecord
	healthRecord = tr
	healthMu.Unlock()
	vol := &switchableVolume{present: true}
	oldChecker := healthChecker
	healthChecker = &hosthealth.Checker{Probe: vol, Now: time.Now}

	fh := &fakeHub{}
	link := newHubLink(hub, control, fh.send)
	fh.link = link
	links.Store(hub, link)
	t.Cleanup(func() {
		links.Delete(hub)
		healthChecker = oldChecker
		healthMu.Lock()
		healthRecord = oldTracker
		healthMu.Unlock()
		SetMissingGrace(nil)
	})
	return &healthRig{r: r, hub: hub, cfgPath: cfgPath, fh: fh, link: link, vol: vol, tracker: tr}
}

// share sets the hub's mounts for the rig's machine and runs one heartbeat check.
func (g *healthRig) heartbeat(mounts ...protocol.FolderMount) []protocol.FolderMount {
	w := g.r.worker(g.hub)
	w.cfgMu.Lock()
	w.cfg.Mounts = mounts
	readOnly := w.cfg.ReadOnly
	w.cfgMu.Unlock()
	g.link.snapshot = func() (string, []protocol.FolderMount, bool) { return g.cfgPath, mounts, readOnly }
	return withHealth(g.hub, mounts, readOnly)
}

func (g *healthRig) share(t *testing.T, id string) hosthealth.ShareView {
	t.Helper()
	for _, h := range g.r.HostHealth().Hubs {
		if h.HubURL != g.hub {
			continue
		}
		for _, s := range h.Shares {
			if s.ID == id {
				return s
			}
		}
	}
	t.Fatalf("share %s isn't on the page", id)
	return hosthealth.ShareView{}
}

func has(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// TestUnpluggedDriveProposesNothingUntilGrace is phase 6's "done when": with a shared drive
// unplugged, the page shows it unavailable since the time it went, offers no removal until the
// grace period has passed, and logs the change. Removing then needs the click, and touches the
// hub's record only.
func TestUnpluggedDriveProposesNothingUntilGrace(t *testing.T) {
	g := newHealthRig(t, 1)
	folder := filepath.Join(t.TempDir(), "Drive")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "keep.txt"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := protocol.FolderMount{ID: "m1", Name: "Drive", LocalPath: folder, Kind: "folder", Enabled: true}
	if out := g.heartbeat(m); out[0].Health != "ok" {
		t.Fatalf("plugged in: %+v", out[0])
	}

	// Unplug: the folder's drive goes away.
	g.vol.plug(false)
	gone := folder + "-unplugged"
	if err := os.Rename(folder, gone); err != nil {
		t.Fatal(err)
	}
	before := time.Now().UTC()
	if out := g.heartbeat(m); out[0].Health != "unavailable" {
		t.Fatalf("unplugged: %+v", out[0])
	}
	g.heartbeat(m) // later heartbeats keep the time it went
	s := g.share(t, "m1")
	if s.Status != hosthealth.StatusUnavailable || s.Since.Before(before.Add(-time.Second)) || s.Since.After(time.Now()) {
		t.Fatalf("page: %+v", s)
	}
	if has(s.Actions, hosthealth.ActionRemove) || s.RemoveFrom == nil || s.RemoveFrom.Sub(s.Since) != DefaultMissingGrace {
		t.Fatalf("removal offered too early: %+v", s)
	}
	if _, err := g.r.HostHealthAction(context.Background(), hosthealth.ActionRequest{HubURL: g.hub, MountID: "m1", Action: hosthealth.ActionRemove}); err == nil {
		t.Fatal("removal went through before the grace period")
	}
	if acts, _ := g.fh.sent(); len(acts) != 0 {
		t.Fatalf("the hub was asked to change something: %+v", acts)
	}
	ev := g.r.HostHealth().Events
	if len(ev) == 0 || ev[0].Kind != "status" || ev[0].To != hosthealth.StatusUnavailable || ev[0].MountID != "m1" {
		t.Fatalf("event log: %+v", ev)
	}

	// Once the grace has passed, removal is offered; it needs the click and removes the hub's
	// record only.
	SetMissingGrace(func() time.Duration { return time.Nanosecond })
	time.Sleep(time.Millisecond)
	if s := g.share(t, "m1"); !has(s.Actions, hosthealth.ActionRemove) {
		t.Fatalf("removal not offered after the grace: %+v", s)
	}
	if _, err := g.r.HostHealthAction(context.Background(), hosthealth.ActionRequest{HubURL: g.hub, MountID: "m1", Action: hosthealth.ActionRemove}); err != nil {
		t.Fatal(err)
	}
	acts, _ := g.fh.sent()
	if len(acts) != 1 || acts[0].Action != protocol.MountRemove || acts[0].MountID != "m1" {
		t.Fatalf("hub actions: %+v", acts)
	}
	if b, err := os.ReadFile(filepath.Join(gone, "keep.txt")); err != nil || string(b) != "mine" {
		t.Fatalf("the folder's files were touched: %q %v", b, err)
	}
	if ev := g.r.HostHealth().Events; ev[0].Kind != "action" || !strings.Contains(ev[0].Detail, "nothing on the disk") {
		t.Fatalf("removal not logged: %+v", ev[0])
	}
}

func TestRelinkApprovesAndTellsTheHub(t *testing.T) {
	g := newHealthRig(t, 1)
	base := t.TempDir()
	m := protocol.FolderMount{ID: "m1", Name: "Photos", LocalPath: filepath.Join(base, "Photos"), Kind: "folder", Enabled: true}
	if out := g.heartbeat(m); out[0].Health != "missing" {
		t.Fatalf("renamed folder: %+v", out[0])
	}
	if s := g.share(t, "m1"); !has(s.Actions, hosthealth.ActionRelink) || has(s.Actions, hosthealth.ActionRemove) {
		t.Fatalf("actions: %v", s.Actions)
	}
	act := func(path string) error {
		_, err := g.r.HostHealthAction(context.Background(), hosthealth.ActionRequest{HubURL: g.hub, MountID: "m1", Action: hosthealth.ActionRelink, Path: path})
		return err
	}

	file := filepath.Join(base, "a.txt")
	_ = os.WriteFile(file, []byte("x"), 0o644)
	if err := act(file); err == nil {
		t.Fatal("relinked a folder share to a file")
	}
	taken := filepath.Join(base, "Taken")
	_ = os.Mkdir(taken, 0o755)
	_ = hosthealth.WriteMarker(taken, hosthealth.Marker{MountID: "someone-else"})
	if err := act(taken); err == nil {
		t.Fatal("relinked to another share's folder")
	}
	if err := act(filepath.Join(base, "nowhere")); err == nil {
		t.Fatal("relinked to a path that isn't there")
	}

	moved := filepath.Join(base, "Photos 2026")
	_ = os.Mkdir(moved, 0o755)
	if err := act(moved); err != nil {
		t.Fatal(err)
	}
	acts, _ := g.fh.sent()
	want, _ := normalizeLocalPath(moved)
	if len(acts) != 1 || acts[0].Action != protocol.MountRelink || acts[0].LocalPath != want {
		t.Fatalf("hub actions: %+v", acts)
	}
	approved, _, _ := LoadApprovals(g.cfgPath)
	if !isApproved(approved, want) {
		t.Fatalf("the new folder wasn't approved here: %v", approved)
	}

	g.fh.mu.Lock()
	g.fh.fail = "nope"
	g.fh.mu.Unlock()
	if err := act(moved); err == nil || err.Error() != "nope" {
		t.Fatalf("the hub's refusal: %v", err)
	}

	// An older hub can't take the change, and the page doesn't offer it.
	old := newHealthRig(t, 0)
	old.heartbeat(m)
	if s := old.share(t, "m1"); has(s.Actions, hosthealth.ActionRelink) {
		t.Fatalf("relink offered against an older hub: %v", s.Actions)
	}
	if _, err := old.r.HostHealthAction(context.Background(), hosthealth.ActionRequest{HubURL: old.hub, MountID: "m1", Action: hosthealth.ActionRelink, Path: moved}); err != errHubTooOld {
		t.Fatalf("older hub: %v", err)
	}
}

func TestAcceptRewritesOnlyTheMarker(t *testing.T) {
	g := newHealthRig(t, 1)
	folder := t.TempDir()
	_ = hosthealth.WriteMarker(folder, hosthealth.Marker{MountID: "old-share"})
	_ = os.WriteFile(filepath.Join(folder, "photo.jpg"), []byte("pixels"), 0o644)
	m := protocol.FolderMount{ID: "m1", Name: "Photos", LocalPath: folder, Kind: "folder", Enabled: true}
	if out := g.heartbeat(m); out[0].Health != "replaced" {
		t.Fatalf("another share's marker: %+v", out[0])
	}
	if s := g.share(t, "m1"); !has(s.Actions, hosthealth.ActionAccept) {
		t.Fatalf("accept not offered: %v", s.Actions)
	}
	if _, err := g.r.HostHealthAction(context.Background(), hosthealth.ActionRequest{HubURL: g.hub, MountID: "m1", Action: hosthealth.ActionAccept}); err != nil {
		t.Fatal(err)
	}
	if mk, err := hosthealth.ReadMarker(folder); err != nil || mk.MountID != "m1" {
		t.Fatalf("marker: %+v %v", mk, err)
	}
	if b, _ := os.ReadFile(filepath.Join(folder, "photo.jpg")); string(b) != "pixels" {
		t.Fatal("a file in the folder changed")
	}
	if out := g.heartbeat(m); out[0].Health != "ok" {
		t.Fatalf("after accepting: %+v", out[0])
	}
	if acts, _ := g.fh.sent(); len(acts) != 0 {
		t.Fatalf("accepting a marker asked the hub for something: %+v", acts)
	}

	// Ignore and undo.
	_ = hosthealth.WriteMarker(folder, hosthealth.Marker{MountID: "old-share"})
	g.heartbeat(m)
	if _, err := g.r.HostHealthAction(context.Background(), hosthealth.ActionRequest{HubURL: g.hub, MountID: "m1", Action: hosthealth.ActionIgnore}); err != nil {
		t.Fatal(err)
	}
	if s := g.share(t, "m1"); !s.Ignored || !has(s.Actions, hosthealth.ActionUnignore) {
		t.Fatalf("ignored: %+v", s)
	}
}

// TestFilePass: references the hub sends are checked against their baseline, a change stays
// flagged until accepted, a move is followed only after a click, and the hub hears the results.
func TestFilePass(t *testing.T) {
	g := newHealthRig(t, 1)
	folder := t.TempDir()
	clip := filepath.Join(folder, "clip.mp4")
	_ = os.WriteFile(clip, []byte("first cut"), 0o644)
	single := filepath.Join(t.TempDir(), "notes.txt")
	_ = os.WriteFile(single, []byte("v1"), 0o644)
	mounts := []protocol.FolderMount{
		{ID: "m1", Name: "Clips", LocalPath: folder, Kind: "folder", Enabled: true},
		{ID: "m2", Name: "Notes", LocalPath: single, Kind: "file", Enabled: true},
		{ID: "m3", Name: "Not approved", LocalPath: folder, Kind: "folder", Enabled: true, NeedsApproval: true},
	}
	g.fh.refs = []protocol.FileRef{
		{Kind: "share", ID: "s1", MountID: "m1", Path: "clip.mp4", Label: "First cut"},
		{Kind: "share", ID: "s3", MountID: "m3", Path: "clip.mp4"},
	}
	g.heartbeat(mounts...)
	ctx := context.Background()
	pass := func() {
		t.Helper()
		if err := g.link.filePass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	pass()
	_, files := g.fh.sent()
	if len(files) != 1 || files[0].ID != "s1" || files[0].Status != "ok" || files[0].FastHash == "" {
		t.Fatalf("first report: %+v", files)
	}
	firstHash := files[0].FastHash

	_ = os.WriteFile(clip, []byte("final cut"), 0o644)
	_ = os.WriteFile(single, []byte("v2"), 0o644)
	pass()
	_, files = g.fh.sent()
	if last := files[len(files)-1]; last.Status != "changed" || last.FastHash != "" {
		t.Fatalf("changed report: %+v", last)
	}
	if out := g.heartbeat(mounts...); out[1].Health != "changed" {
		t.Fatalf("single-file share after a change: %+v", out[1])
	}
	rep := g.r.HostHealth()
	if len(rep.Hubs) != 1 || len(rep.Hubs[0].Files) != 1 || rep.Hubs[0].Files[0].ShareName != "Clips" || !has(rep.Hubs[0].Files[0].Actions, hosthealth.ActionAccept) {
		t.Fatalf("page files: %+v", rep.Hubs)
	}

	if _, err := g.r.HostHealthAction(ctx, hosthealth.ActionRequest{HubURL: g.hub, Ref: "share:s1", Action: hosthealth.ActionAccept}); err != nil {
		t.Fatal(err)
	}
	_, files = g.fh.sent()
	if last := files[len(files)-1]; last.Status != "ok" || last.FastHash == "" || last.FastHash == firstHash {
		t.Fatalf("accepted change sent to the hub: %+v", last)
	}
	if _, err := g.r.HostHealthAction(ctx, hosthealth.ActionRequest{HubURL: g.hub, MountID: "m2", Action: hosthealth.ActionAccept}); err != nil {
		t.Fatal(err)
	}
	if out := g.heartbeat(mounts...); out[1].Health != "ok" {
		t.Fatalf("single-file share after accepting: %+v", out[1])
	}

	// Moved inside the share.
	if err := os.Mkdir(filepath.Join(folder, "cuts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(clip, filepath.Join(folder, "cuts", "final.mp4")); err != nil {
		t.Fatal(err)
	}
	pass()
	f, _ := g.tracker.File(g.hub, "share:s1")
	if !hosthealth.MovedLookupSupported {
		if f.Status != hosthealth.StatusMissing {
			t.Fatalf("moved without an ID lookup: %+v", f)
		}
		return
	}
	if f.Status != hosthealth.StatusMoved || f.NewPath != "cuts/final.mp4" {
		t.Fatalf("moved: %+v", f)
	}
	if acts, _ := g.fh.sent(); len(acts) != 0 {
		t.Fatal("a move was followed without a click")
	}
	if _, err := g.r.HostHealthAction(ctx, hosthealth.ActionRequest{HubURL: g.hub, Ref: "share:s1", Action: hosthealth.ActionAccept}); err != nil {
		t.Fatal(err)
	}
	acts, _ := g.fh.sent()
	if len(acts) != 1 || acts[0].Action != protocol.MountRepoint || acts[0].RefID != "s1" || acts[0].NewPath != "cuts/final.mp4" {
		t.Fatalf("repoint: %+v", acts)
	}
	if f, _ := g.tracker.File(g.hub, "share:s1"); f.Status != hosthealth.StatusOK || f.Path != "cuts/final.mp4" {
		t.Fatalf("after repoint: %+v", f)
	}
}

// TestFilePassAgainstAnOlderHub checks single-file shares only and asks the hub nothing.
func TestFilePassAgainstAnOlderHub(t *testing.T) {
	g := newHealthRig(t, 0)
	single := filepath.Join(t.TempDir(), "notes.txt")
	_ = os.WriteFile(single, []byte("v1"), 0o644)
	g.heartbeat(protocol.FolderMount{ID: "m2", Name: "Notes", LocalPath: single, Kind: "file", Enabled: true})
	if err := g.link.filePass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if g.fh.asked != 0 {
		t.Fatal("asked an older hub for references")
	}
	if s, _ := g.tracker.Share(g.hub, "m2"); s.File == nil || s.File.Baseline.FastHash == "" {
		t.Fatalf("single-file share not checked: %+v", s)
	}
}
