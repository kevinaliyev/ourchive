// Package hosthealth checks this device's own shared folders and files (design §11). It only
// reports: it never removes, renames or rewrites user data, and it proposes removing a share only
// after the grace period (hosts.missing_grace in preferences.toml), for the user to confirm.
//
// A shared folder gets a hidden marker file (.ourchive-mount) holding the mount ID, so the check
// can tell a folder that was replaced by a different one from the original. Single-file mounts
// have no marker; they are checked by existence and fast hash.
package hosthealth

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/ourchive/ourchive/internal/vfs"
)

// Status is a mount's or file's health, as reported to the user and (fields only) to hubs.
type Status string

const (
	// StatusOK: everything matches.
	StatusOK Status = "ok"
	// StatusUnavailable: the volume is gone (an unplugged drive, a sleeping NAS).
	StatusUnavailable Status = "unavailable"
	// StatusMissing: the volume is there but the path is gone.
	StatusMissing Status = "missing"
	// StatusReplaced: something else is at the path (marker mismatch, or a file where a folder was).
	StatusReplaced Status = "replaced"
	// StatusMoved: the file was found at a new path (reserved; needs a file-ID search).
	StatusMoved Status = "moved"
	// StatusChanged: the file's fast hash differs.
	StatusChanged Status = "changed"
)

// MarkerName is the hidden file in each shared folder.
const MarkerName = vfs.MountMarkerName

// Marker is the content of MarkerName.
type Marker struct {
	MountID   string    `json:"mount_id"`
	CreatedAt time.Time `json:"created_at"`
	// VolumeID identifies the volume the folder was on (Windows volume serial, or the device ID
	// elsewhere). Empty when it couldn't be read.
	VolumeID string `json:"volume_id,omitempty"`
}

// ReadMarker reads the marker in folder. It returns fs.ErrNotExist when there is none.
func ReadMarker(folder string) (*Marker, error) {
	b, err := os.ReadFile(filepath.Join(folder, MarkerName))
	if err != nil {
		return nil, err
	}
	var m Marker
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("unreadable marker: %w", err)
	}
	return &m, nil
}

// WriteMarker writes (or overwrites) the marker in folder and hides it where the OS has a hidden
// attribute. Writing the marker is the only change this package makes on disk.
func WriteMarker(folder string, m Marker) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	path := filepath.Join(folder, MarkerName)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		return err
	}
	return hideFile(path)
}

// Kind says whether a mount shares a folder or a single file.
type Kind string

const (
	KindFolder Kind = "folder"
	KindFile   Kind = "file"
)

// Mount is one share root to check, as the agent knows it from the hub's config.
type Mount struct {
	ID   string
	Kind Kind
	Path string
	// VolumeID is the volume recorded when the mount was created, if known.
	VolumeID string
	// FastHash is the expected fast hash of a single-file mount, if known.
	FastHash string
}

// Result is one check's outcome.
type Result struct {
	MountID string    `json:"mount_id"`
	Status  Status    `json:"status"`
	Detail  string    `json:"detail,omitempty"`
	At      time.Time `json:"at"`
	// NeedsMarker is set for a healthy folder that has no marker yet; the caller may write one.
	NeedsMarker bool `json:"needs_marker,omitempty"`
	// VolumeID is the volume the folder's own marker recorded, for later checks (Mount.VolumeID).
	VolumeID string `json:"volume_id,omitempty"`
	// Accept says what accepting this status would do: "marker" (mark this folder as the
	// share), "hash" (take a single file's new contents) or "relink" (follow a moved file).
	// Empty when there is nothing to accept.
	Accept string `json:"accept,omitempty"`
}

// Probe is the filesystem as the checker sees it. OSProbe is the real one; tests use fakes.
type Probe interface {
	Stat(path string) (fs.FileInfo, error)
	// Volume reports the ID of the volume path is on (or would be on) and whether that volume is
	// currently attached.
	Volume(path string) (id string, present bool)
	FastHash(path string) (string, error)
}

// Checker runs checks with a Probe and a clock.
type Checker struct {
	Probe Probe
	Now   func() time.Time
	// FindByID finds a file by its recorded ID (see Baseline.FileID); nil uses the OS lookup,
	// which only Windows has. Tests set it.
	FindByID func(hint, id string) (string, error)
}

// NewChecker returns a Checker on the real filesystem.
func NewChecker() *Checker { return &Checker{Probe: OSProbe{}, Now: time.Now} }

// CheckMount checks one mount root.
func (c *Checker) CheckMount(m Mount) Result {
	r := Result{MountID: m.ID, At: c.Now().UTC(), Status: StatusOK}
	info, err := c.Probe.Stat(m.Path)
	if err != nil {
		vol, present := c.Probe.Volume(m.Path)
		switch {
		case !present:
			r.Status, r.Detail = StatusUnavailable, "the drive or network location isn't connected"
		case m.VolumeID != "" && vol != m.VolumeID:
			r.Status, r.Detail = StatusUnavailable, "a different drive is connected where this one was"
		case errors.Is(err, fs.ErrNotExist):
			r.Status, r.Detail = StatusMissing, "the path no longer exists"
		default:
			r.Status, r.Detail = StatusMissing, err.Error()
		}
		return r
	}
	switch m.Kind {
	case KindFile:
		if info.IsDir() {
			r.Status, r.Detail = StatusReplaced, "a folder is now where the shared file was"
			return r
		}
		if m.FastHash != "" {
			h, err := c.Probe.FastHash(m.Path)
			if err != nil {
				r.Status, r.Detail = StatusMissing, "can't read the file: "+err.Error()
			} else if h != m.FastHash {
				r.Status, r.Detail = StatusChanged, "the file's contents changed"
			}
		}
	default:
		if !info.IsDir() {
			r.Status, r.Detail = StatusReplaced, "a file is now where the shared folder was"
			return r
		}
		mk, err := ReadMarker(m.Path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			// A folder of the same name on another drive isn't this share: don't mark it.
			if vol, present := c.Probe.Volume(m.Path); m.VolumeID != "" && present && vol != "" && vol != m.VolumeID {
				r.Status, r.Detail, r.Accept = StatusReplaced, "a different drive is connected here, and this folder isn't marked as the share", "marker"
				return r
			}
			r.NeedsMarker = true
		case err != nil:
			r.Status, r.Detail, r.Accept = StatusReplaced, err.Error(), "marker"
		case mk.MountID != m.ID:
			r.Status, r.Detail, r.Accept = StatusReplaced, "this folder belongs to a different share", "marker"
		default:
			r.VolumeID = mk.VolumeID
		}
	}
	return r
}

// ProposeRemoval reports whether the app may offer to remove a share: only for missing or
// unavailable mounts, and only once they have been so for at least grace. The user still has to
// confirm; nothing is removed automatically.
func ProposeRemoval(status Status, since, now time.Time, grace time.Duration) bool {
	if status != StatusMissing && status != StatusUnavailable {
		return false
	}
	return !since.IsZero() && now.Sub(since) >= grace
}
