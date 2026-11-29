package hosthealth

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fakeVolumes wraps the real filesystem but lets a test unplug the volume or swap its ID.
type fakeVolumes struct {
	OSProbe
	id      string
	present bool
}

func (f fakeVolumes) Volume(string) (string, bool) { return f.id, f.present }

func checker(p Probe) *Checker {
	return &Checker{Probe: p, Now: func() time.Time { return time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC) }}
}

func TestFolderStatuses(t *testing.T) {
	dir := t.TempDir()
	folder := filepath.Join(dir, "Media")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	attached := fakeVolumes{id: "vol1", present: true}
	m := Mount{ID: "m1", Kind: KindFolder, Path: folder, VolumeID: "vol1"}

	// A healthy folder without a marker asks for one; with its own marker it's simply ok.
	if r := checker(attached).CheckMount(m); r.Status != StatusOK || !r.NeedsMarker {
		t.Fatalf("no marker yet: %+v", r)
	}
	if err := WriteMarker(folder, Marker{MountID: "m1", CreatedAt: time.Now(), VolumeID: "vol1"}); err != nil {
		t.Fatal(err)
	}
	if r := checker(attached).CheckMount(m); r.Status != StatusOK || r.NeedsMarker {
		t.Fatalf("own marker: %+v", r)
	}
	// Another share's folder at the same path is "replaced".
	if r := checker(attached).CheckMount(Mount{ID: "m2", Kind: KindFolder, Path: folder}); r.Status != StatusReplaced {
		t.Fatalf("other share's marker: %+v", r)
	}

	gone := Mount{ID: "m1", Kind: KindFolder, Path: filepath.Join(dir, "Gone"), VolumeID: "vol1"}
	// Path gone, volume attached: missing.
	if r := checker(attached).CheckMount(gone); r.Status != StatusMissing {
		t.Fatalf("missing: %+v", r)
	}
	// Volume detached: unavailable, not missing.
	if r := checker(fakeVolumes{present: false}).CheckMount(gone); r.Status != StatusUnavailable {
		t.Fatalf("unplugged: %+v", r)
	}
	// A different volume in the same place: unavailable too.
	if r := checker(fakeVolumes{id: "vol2", present: true}).CheckMount(gone); r.Status != StatusUnavailable {
		t.Fatalf("other volume: %+v", r)
	}

	// A file where the folder was: replaced.
	file := filepath.Join(dir, "notafolder")
	_ = os.WriteFile(file, []byte("x"), 0o644)
	if r := checker(attached).CheckMount(Mount{ID: "m1", Kind: KindFolder, Path: file}); r.Status != StatusReplaced {
		t.Fatalf("file instead of folder: %+v", r)
	}
}

func TestFileStatuses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "clip.mp4")
	if err := os.WriteFile(path, []byte("original contents"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := fakeVolumes{id: "v", present: true}
	hash, err := p.FastHash(path)
	if err != nil {
		t.Fatal(err)
	}
	m := Mount{ID: "f1", Kind: KindFile, Path: path, FastHash: hash}
	if r := checker(p).CheckMount(m); r.Status != StatusOK {
		t.Fatalf("unchanged file: %+v", r)
	}
	if err := os.WriteFile(path, []byte("edited contents!!"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := checker(p).CheckMount(m); r.Status != StatusChanged {
		t.Fatalf("edited file: %+v", r)
	}
}

func TestMarkerIsWrittenAndHidden(t *testing.T) {
	dir := t.TempDir()
	if err := WriteMarker(dir, Marker{MountID: "abc", VolumeID: "v"}); err != nil {
		t.Fatal(err)
	}
	m, err := ReadMarker(dir)
	if err != nil || m.MountID != "abc" {
		t.Fatalf("ReadMarker = %+v, %v", m, err)
	}
	if _, err := ReadMarker(t.TempDir()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("folder without a marker: %v, want fs.ErrNotExist", err)
	}
}

func TestRemovalIsOnlyProposedAfterGrace(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	grace := 7 * 24 * time.Hour
	cases := []struct {
		status Status
		since  time.Time
		want   bool
	}{
		{StatusUnavailable, now.Add(-time.Hour), false}, // just unplugged: nothing proposed
		{StatusUnavailable, now.Add(-8 * 24 * time.Hour), true},
		{StatusMissing, now.Add(-7 * 24 * time.Hour), true},
		{StatusReplaced, now.Add(-30 * 24 * time.Hour), false}, // needs a decision, not removal
		{StatusChanged, now.Add(-30 * 24 * time.Hour), false},
		{StatusMissing, time.Time{}, false},
	}
	for _, c := range cases {
		if got := ProposeRemoval(c.status, c.since, now, grace); got != c.want {
			t.Errorf("ProposeRemoval(%s, %v ago) = %v, want %v", c.status, now.Sub(c.since), got, c.want)
		}
	}
}

func TestEventLogKeepsTheLatest(t *testing.T) {
	l, err := OpenLog(filepath.Join(t.TempDir(), "logs", "host-health.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for i, to := range []Status{StatusOK, StatusUnavailable, StatusOK} {
		if err := l.Append(Event{MountID: "m1", Kind: "status", To: to, Detail: string(rune('a' + i))}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := l.Recent(2)
	if err != nil || len(got) != 2 || got[0].To != StatusUnavailable || got[1].To != StatusOK {
		t.Fatalf("Recent(2) = %+v, %v", got, err)
	}
}

func TestRealVolumeIsPresent(t *testing.T) {
	id, present := OSProbe{}.Volume(t.TempDir())
	if !present {
		t.Fatal("the temp directory's volume should be present")
	}
	t.Logf("temp volume id %q", id)
}
