//go:build !windows

package hosthealth

import (
	"fmt"
	"os"
	"syscall"
)

// volumeOf returns the device ID of the nearest existing ancestor of path. An unmounted mount
// point usually still exists as an empty directory on the parent device, so callers compare the
// ID with the one recorded at creation (Mount.VolumeID) to tell "unavailable" from "missing".
func volumeOf(path string) (string, bool) {
	info, err := os.Stat(nearestExisting(path))
	if err != nil {
		return "", false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", true
	}
	return fmt.Sprintf("%x", uint64(st.Dev)), true
}

// hideFile is a no-op: the leading dot already hides the marker.
func hideFile(string) error { return nil }
