package agentcore

import (
	"log"
	"sync"
	"time"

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

// withHealth adds each mount's host-health status. A healthy folder without a marker gets one,
// unless this machine is read-only: the marker is the only thing host health ever writes, and it
// never changes or removes user data.
func withHealth(mounts []protocol.FolderMount, readOnly bool) []protocol.FolderMount {
	out := make([]protocol.FolderMount, len(mounts))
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
		kind := hosthealth.KindFolder
		if m.Kind == "file" {
			kind = hosthealth.KindFile
		}
		res := healthChecker.CheckMount(hosthealth.Mount{ID: m.ID, Kind: kind, Path: path})
		out[i].Health = string(res.Status)
		out[i].HealthDetail = res.Detail
		if res.NeedsMarker && !readOnly {
			if _, tried := markedFolders.LoadOrStore(m.ID+"\x00"+path, true); !tried {
				vol, _ := hosthealth.OSProbe{}.Volume(path)
				mk := hosthealth.Marker{MountID: m.ID, CreatedAt: time.Now().UTC(), VolumeID: vol}
				if err := hosthealth.WriteMarker(path, mk); err != nil {
					log.Printf("host health: could not mark %q: %v", path, err)
				}
			}
		}
	}
	return out
}
