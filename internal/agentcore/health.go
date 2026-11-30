package agentcore

import (
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/ourchive/ourchive/internal/agentlog"
	"github.com/ourchive/ourchive/internal/hosthealth"
	"github.com/ourchive/ourchive/internal/vfs"
	"github.com/ourchive/ourchive/pkg/protocol"
)

// healthChecker checks mount roots for the manifest (design §11). A check is a stat, a small
// marker read and a volume lookup per mount, cheap enough for every heartbeat.
var healthChecker = hosthealth.NewChecker()

// markedFolders remembers markers this process already tried to write, so a folder that refuses
// one (permissions, a read-only share) isn't retried every heartbeat.
var markedFolders sync.Map

// DefaultMissingGrace is hosts.missing_grace's default.
const DefaultMissingGrace = 7 * 24 * time.Hour

var (
	healthMu      sync.Mutex
	healthRecord  = hosthealth.NewTracker()
	missingGraceF = func() time.Duration { return DefaultMissingGrace }
)

// EnableHostHealthFiles keeps this device's host-health record in statePath and its event log in
// logPath (design §11). `ourchive-agent run`, the app's background service and the window's own
// engine call it; tests and one-off commands keep the record in memory and log nothing. A record
// that can't be read is moved aside, and the record starts again.
func EnableHostHealthFiles(statePath, logPath string) {
	l, err := hosthealth.OpenLog(logPath)
	if err != nil {
		log.Printf("host health: no event log (%v)", err)
		l = nil
	}
	t, err := hosthealth.OpenTracker(statePath, l)
	if err != nil {
		log.Printf("host health: starting a new record, could not read %s: %v", statePath, err)
		_ = os.Rename(statePath, statePath+".unreadable")
	}
	healthMu.Lock()
	healthRecord = t
	healthMu.Unlock()
}

// SetMissingGrace sets where hosts.missing_grace comes from (the app's preferences).
func SetMissingGrace(f func() time.Duration) {
	healthMu.Lock()
	defer healthMu.Unlock()
	if f == nil {
		f = func() time.Duration { return DefaultMissingGrace }
	}
	missingGraceF = f
}

func healthTracker() *hosthealth.Tracker {
	healthMu.Lock()
	defer healthMu.Unlock()
	return healthRecord
}

func missingGrace() time.Duration {
	healthMu.Lock()
	f := missingGraceF
	healthMu.Unlock()
	if g := f(); g > 0 {
		return g
	}
	return DefaultMissingGrace
}

func mountKind(m protocol.FolderMount) hosthealth.Kind {
	if m.Kind == "file" {
		return hosthealth.KindFile
	}
	return hosthealth.KindFolder
}

// withHealth adds each mount's host-health status and records it for the Host health page. A
// healthy folder without a marker gets one, unless this machine is read-only: the marker is the
// only thing host health ever writes, and it never changes or removes user data.
func withHealth(hub string, mounts []protocol.FolderMount, readOnly bool) []protocol.FolderMount {
	tr := healthTracker()
	out := make([]protocol.FolderMount, len(mounts))
	var checks []hosthealth.ShareCheck
	index := map[string]int{}
	for i, m := range mounts {
		out[i] = m
		// A folder its owner hasn't approved here is neither checked nor marked.
		if !m.Enabled || m.NeedsApproval {
			continue
		}
		path, err := vfs.ExpandLocalPath(m.LocalPath)
		if err != nil {
			continue
		}
		kind := mountKind(m)
		res := healthChecker.CheckMount(hosthealth.Mount{ID: m.ID, Kind: kind, Path: path, VolumeID: tr.ShareVolume(hub, m.ID)})
		if res.NeedsMarker && !readOnly {
			if _, tried := markedFolders.LoadOrStore(m.ID+"\x00"+path, true); !tried {
				vol, _ := hosthealth.OSProbe{}.Volume(path)
				mk := hosthealth.Marker{MountID: m.ID, CreatedAt: time.Now().UTC(), VolumeID: vol}
				if err := hosthealth.WriteMarker(path, mk); err != nil {
					log.Printf("host health: could not mark %q: %v", path, err)
				} else {
					res.VolumeID = vol
				}
			}
		}
		checks = append(checks, hosthealth.ShareCheck{ID: m.ID, Name: m.Name, Kind: kind, Path: path, Result: res})
		index[m.ID] = i
	}
	for id, res := range tr.ObserveShares(hub, checks) {
		i := index[id]
		out[i].Health = string(res.Status)
		out[i].HealthDetail = res.Detail
	}
	return out
}

// HostHealthPaths are where EnableHostHealthFiles keeps the record (beside usage.json) and the
// event log (in the agent's log folder, %LOCALAPPDATA%\Ourchive\logs on Windows).
func HostHealthPaths() (statePath, logPath string) {
	return filepath.Join(ConfigDir(), "host-health.json"), filepath.Join(agentlog.Dir(), "host-health.jsonl")
}
