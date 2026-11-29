package hosthealth

import (
	"io/fs"
	"os"
	"path/filepath"

	"github.com/ourchive/ourchive/internal/vfs"
)

// OSProbe reads the real filesystem.
type OSProbe struct{}

func (OSProbe) Stat(path string) (fs.FileInfo, error) { return os.Stat(path) }

func (OSProbe) Volume(path string) (string, bool) { return volumeOf(path) }

func (OSProbe) FastHash(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	return vfs.ComputeFastHash(f, info.Size())
}

// nearestExisting walks up from path to the closest ancestor that exists.
func nearestExisting(path string) string {
	p := filepath.Clean(path)
	for {
		if _, err := os.Stat(p); err == nil {
			return p
		}
		parent := filepath.Dir(p)
		if parent == p {
			return p
		}
		p = parent
	}
}
