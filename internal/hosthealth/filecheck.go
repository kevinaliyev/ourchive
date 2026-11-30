package hosthealth

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/ourchive/ourchive/internal/vfs"
)

// FileCheckInterval is the 6-hour rule (design §11): referenced files cost a read each, so they
// are checked once per interval, not on every heartbeat.
const FileCheckInterval = 6 * time.Hour

// Baseline is what a referenced file looked like when it was last accepted: its fast hash and
// size, and its file ID (NTFS file index, or device and inode), re-recorded on every ok check.
type Baseline struct {
	FastHash string `json:"fast_hash,omitempty"`
	Size     int64  `json:"size,omitempty"`
	FileID   string `json:"file_id,omitempty"`
}

// FileRef is one file or folder a hub references (a share link, a tagged item) or a single-file
// share, to check.
type FileRef struct {
	// Root is the folder the path is inside: the share's folder, or a single-file share's parent.
	Root string
	// RelPath is the forward-slash path inside Root ("" is Root itself).
	RelPath string
	IsDir   bool
	// Within is the folder a moved file must still be inside to count as moved (the share's
	// folder). Empty accepts any new place on the same volume (a single-file share).
	Within string
	Expect Baseline
}

// FileResult is a file check's outcome.
type FileResult struct {
	Status Status `json:"status"`
	Detail string `json:"detail,omitempty"`
	// NewPath is where a moved file is now: an absolute local path.
	NewPath string `json:"new_path,omitempty"`
	// Current is what's on disk now (hash and size for files, file ID for both). Empty when the
	// path is gone.
	Current Baseline `json:"current,omitempty"`
}

// errOutsideRoot is a reference whose path leaves its share.
var errOutsideRoot = errors.New("not a path inside the share")

// CheckFile checks one referenced file or folder. It opens the path through os.Root, so a
// reference (or a link inside the share) can't make it read outside the share's folder. It reads
// at most the fast hash's three 64 KB samples and never writes.
func (c *Checker) CheckFile(ref FileRef) FileResult {
	rel, err := cleanRel(ref.RelPath)
	if err != nil {
		return FileResult{Status: StatusMissing, Detail: err.Error()}
	}
	root, err := os.OpenRoot(ref.Root)
	if err != nil {
		return FileResult{Status: StatusMissing, Detail: "the share's folder can't be opened"}
	}
	defer root.Close()

	f, err := root.Open(rel)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return FileResult{Status: StatusMissing, Detail: "can't open it: " + plainErr(err)}
		}
		if p, ok := c.findMoved(ref); ok {
			return FileResult{Status: StatusMoved, Detail: "moved to " + p, NewPath: p}
		}
		return FileResult{Status: StatusMissing, Detail: "it's no longer there"}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return FileResult{Status: StatusMissing, Detail: "can't read it: " + plainErr(err)}
	}
	cur := Baseline{}
	if id, err := fileIDOf(f); err == nil {
		cur.FileID = id
	}
	if info.IsDir() != ref.IsDir {
		if ref.IsDir {
			return FileResult{Status: StatusReplaced, Detail: "a file is now where the folder was", Current: cur}
		}
		return FileResult{Status: StatusReplaced, Detail: "a folder is now where the file was", Current: cur}
	}
	if info.IsDir() {
		return FileResult{Status: StatusOK, Current: cur}
	}
	h, err := vfs.ComputeFastHash(f, info.Size())
	if err != nil {
		return FileResult{Status: StatusMissing, Detail: "can't read it: " + plainErr(err), Current: cur}
	}
	cur.FastHash, cur.Size = h, info.Size()
	if ref.Expect.FastHash != "" && h != ref.Expect.FastHash {
		return FileResult{Status: StatusChanged, Detail: "its contents changed", Current: cur}
	}
	return FileResult{Status: StatusOK, Current: cur}
}

// findMoved looks the file up by its recorded ID (Windows only) and accepts the result only
// inside ref.Within, so a file moved out of its share isn't followed there.
func (c *Checker) findMoved(ref FileRef) (string, bool) {
	if ref.Expect.FileID == "" {
		return "", false
	}
	find := c.FindByID
	if find == nil {
		find = findFileByID
	}
	found, err := find(ref.Root, ref.Expect.FileID)
	if err != nil || found == "" {
		return "", false
	}
	if ref.Within == "" {
		return found, true
	}
	within, err := resolvedPath(ref.Within)
	if err != nil {
		within = ref.Within
	}
	if !insidePath(within, found) {
		return "", false
	}
	return found, true
}

// cleanRel turns a hub's forward-slash path into an os.Root path, refusing anything that would
// leave the root (os.Root refuses it too).
func cleanRel(p string) (string, error) {
	p = strings.TrimLeft(strings.ReplaceAll(strings.TrimSpace(p), `\`, "/"), "/")
	if p == "" {
		return ".", nil
	}
	if filepath.VolumeName(filepath.FromSlash(p)) != "" {
		return "", errOutsideRoot
	}
	clean := path.Clean(p)
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", errOutsideRoot
	}
	return filepath.FromSlash(clean), nil
}

// RelInside returns target as a forward-slash path inside root, comparing the resolved forms of
// both (so subst drives and links agree), and whether it is inside at all.
func RelInside(root, target string) (string, bool) {
	r, err := resolvedPath(root)
	if err != nil {
		r = root
	}
	if !insidePath(r, target) {
		return "", false
	}
	rel, err := filepath.Rel(filepath.Clean(r), filepath.Clean(target))
	if err != nil {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

func insidePath(root, target string) bool {
	root, target = filepath.Clean(root), filepath.Clean(target)
	fold := filepath.Separator == '\\'
	if fold {
		root, target = strings.ToLower(root), strings.ToLower(target)
	}
	if root == target {
		return true
	}
	return strings.HasPrefix(target, strings.TrimRight(root, `\/`)+string(filepath.Separator))
}

// plainErr drops the path an *fs.PathError repeats.
func plainErr(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}
