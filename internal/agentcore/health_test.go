package agentcore

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ourchive/ourchive/internal/hosthealth"
	"github.com/ourchive/ourchive/pkg/protocol"
)

// TestWithHealthMarksAndReports: a healthy folder gets a marker once and reports ok; a missing
// folder reports missing; read-only machines and disabled mounts are left alone.
func TestWithHealthMarksAndReports(t *testing.T) {
	dir := t.TempDir()
	shared := filepath.Join(dir, "clips")
	readOnly := filepath.Join(dir, "ro")
	for _, d := range []string{shared, readOnly} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mounts := []protocol.FolderMount{
		{ID: "m-ok", LocalPath: shared, Kind: "folder", Enabled: true},
		{ID: "m-gone", LocalPath: filepath.Join(dir, "gone"), Kind: "folder", Enabled: true},
		{ID: "m-off", LocalPath: shared, Kind: "folder", Enabled: false},
	}
	out := withHealth("https://marks.example", mounts, false)
	if out[0].Health != "ok" {
		t.Fatalf("healthy folder: %+v", out[0])
	}
	mk, err := hosthealth.ReadMarker(shared)
	if err != nil || mk.MountID != "m-ok" {
		t.Fatalf("marker: %+v, %v", mk, err)
	}
	if out[1].Health != "missing" && out[1].Health != "unavailable" {
		t.Fatalf("missing folder: %+v", out[1])
	}
	if out[2].Health != "" {
		t.Fatalf("disabled mount was checked: %+v", out[2])
	}

	// A read-only machine reports health but never writes a marker.
	ro := withHealth("https://marks.example", []protocol.FolderMount{{ID: "m-ro", LocalPath: readOnly, Kind: "folder", Enabled: true}}, true)
	if ro[0].Health != "ok" {
		t.Fatalf("read-only folder: %+v", ro[0])
	}
	if _, err := os.Stat(filepath.Join(readOnly, hosthealth.MarkerName)); !os.IsNotExist(err) {
		t.Fatalf("read-only machine wrote a marker: %v", err)
	}

	// Another share pointed at the marked folder is reported as replaced, not silently adopted.
	other := withHealth("https://marks.example", []protocol.FolderMount{{ID: "m-other", LocalPath: shared, Kind: "folder", Enabled: true}}, false)
	if other[0].Health != "replaced" {
		t.Fatalf("folder marked for another share: %+v", other[0])
	}
}
