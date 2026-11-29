//go:build windows

package hosthealth

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// volumeOf returns the serial number of path's volume (drive letter or UNC share) and whether it
// is attached.
func volumeOf(path string) (string, bool) {
	root := filepath.VolumeName(filepath.Clean(path)) + `\`
	if _, err := os.Stat(root); err != nil {
		return "", false
	}
	p, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return "", true
	}
	var serial uint32
	if err := windows.GetVolumeInformation(p, nil, 0, &serial, nil, nil, nil, 0); err != nil {
		return "", true
	}
	return fmt.Sprintf("%08x", serial), true
}

func hideFile(path string) error {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	attrs, err := windows.GetFileAttributes(p)
	if err != nil {
		return err
	}
	return windows.SetFileAttributes(p, attrs|windows.FILE_ATTRIBUTE_HIDDEN)
}
