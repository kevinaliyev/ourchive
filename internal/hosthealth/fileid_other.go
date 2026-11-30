//go:build !windows

package hosthealth

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// fileIDOf returns "<device>:<inode>" for an open file.
func fileIDOf(f *os.File) (string, error) {
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", errors.New("no inode on this filesystem")
	}
	return fmt.Sprintf("%x:%x", uint64(st.Dev), uint64(st.Ino)), nil
}

// errNoIDLookup: finding a file by its inode needs CAP_DAC_READ_SEARCH on Linux
// (open_by_handle_at), and macOS's /.vol lookup isn't wired up. A tree walk is ruled out (design
// §11: no full scans), so a file that moved is reported missing here.
var errNoIDLookup = errors.New("finding a moved file by its ID isn't supported on this OS")

func findFileByID(string, string) (string, error) { return "", errNoIDLookup }

func resolvedPath(path string) (string, error) { return filepath.EvalSymlinks(path) }

// MovedLookupSupported reports whether this OS can find a moved file by its ID.
const MovedLookupSupported = false
