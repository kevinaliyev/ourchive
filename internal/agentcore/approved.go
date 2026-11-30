package agentcore

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/ourchive/ourchive/internal/vfs"
	"github.com/ourchive/ourchive/pkg/protocol"
)

// NotApprovedMsg is the reject message of a share whose folder wasn't approved on this machine.
const NotApprovedMsg = "Not approved on this machine"

// A hub can ask a machine to share any path, so the machine keeps its own list of folders its
// owner approved for that hub: picked in the native picker here, approved in the app on this
// computer, or with `ourchive-agent approve`. Only those (and anything inside them) are served.
// The list sits beside the hub config, which the agent rewrites on every settings push.
type approvalFile struct {
	Folders []string `json:"folders"`
}

var approvalMu sync.Mutex

func approvalsPath(cfgPath string) string { return cfgPath + ".approved" }

// LoadApprovals returns the folders approved for the hub whose config is cfgPath, and whether
// a list exists at all.
func LoadApprovals(cfgPath string) ([]string, bool, error) {
	approvalMu.Lock()
	defer approvalMu.Unlock()
	return loadApprovalsLocked(cfgPath)
}

func loadApprovalsLocked(cfgPath string) ([]string, bool, error) {
	data, err := os.ReadFile(approvalsPath(cfgPath))
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var f approvalFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, true, fmt.Errorf("%s: %w", approvalsPath(cfgPath), err)
	}
	return f.Folders, true, nil
}

func saveApprovalsLocked(cfgPath string, folders []string) error {
	sort.Strings(folders)
	data, err := json.MarshalIndent(approvalFile{Folders: folders}, "", "  ")
	if err != nil {
		return err
	}
	if dir := filepath.Dir(cfgPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	tmp := approvalsPath(cfgPath) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, approvalsPath(cfgPath))
}

// normalizeLocalPath turns a path as a hub or a picker gives it into the absolute, cleaned form
// approvals are compared in.
func normalizeLocalPath(p string) (string, error) {
	abs, err := vfs.ExpandLocalPath(strings.TrimSpace(p))
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	return abs, nil
}

// ApproveFolder approves path (a folder or a single file) for the hub whose config is cfgPath.
// Approving something already covered by an approved folder changes nothing.
func ApproveFolder(cfgPath, path string) error {
	abs, err := normalizeLocalPath(path)
	if err != nil {
		return err
	}
	approvalMu.Lock()
	defer approvalMu.Unlock()
	folders, _, err := loadApprovalsLocked(cfgPath)
	if err != nil {
		return err
	}
	if isApproved(folders, abs) {
		return nil
	}
	if err := saveApprovalsLocked(cfgPath, append(folders, abs)); err != nil {
		return err
	}
	log.Printf("approved %s for sharing (%s)", abs, filepath.Base(cfgPath))
	return nil
}

// seedApprovals gives a config that has never had an approval list one holding the folders it
// already shares, so upgrading doesn't stop existing shares. It returns the list in force.
func seedApprovals(cfgPath string, mounts []protocol.FolderMount) []string {
	approvalMu.Lock()
	defer approvalMu.Unlock()
	folders, exists, err := loadApprovalsLocked(cfgPath)
	if err != nil {
		log.Printf("folder approvals: %v (sharing only --allow-dir folders until it's fixed)", err)
		return nil
	}
	if exists {
		return folders
	}
	for _, m := range mounts {
		// A share already waiting for approval was never approved; don't let a missing list
		// approve it.
		if m.NeedsApproval {
			continue
		}
		if abs, err := normalizeLocalPath(m.LocalPath); err == nil && !isApproved(folders, abs) {
			folders = append(folders, abs)
		}
	}
	if err := saveApprovalsLocked(cfgPath, folders); err != nil {
		log.Printf("folder approvals: %v", err)
	}
	return folders
}

// WaitingApproval returns the shares in mounts (as a hub config saved them) that still wait for
// approval. The saved flags only change on the hub's next settings push, so a folder approved
// since then is left out.
func WaitingApproval(cfgPath string, mounts []protocol.FolderMount) []protocol.FolderMount {
	approved := currentApprovals(cfgPath)
	var out []protocol.FolderMount
	for _, m := range mounts {
		if !m.NeedsApproval {
			continue
		}
		if abs, err := normalizeLocalPath(m.LocalPath); err == nil && isApproved(approved, abs) {
			continue
		}
		out = append(out, m)
	}
	return out
}

// currentApprovals reads the list for a check; a broken or missing list approves nothing.
func currentApprovals(cfgPath string) []string {
	folders, _, err := LoadApprovals(cfgPath)
	if err != nil {
		log.Printf("folder approvals: %v", err)
	}
	return folders
}

// isApproved reports whether target (absolute, normalized) is an approved folder or inside one.
func isApproved(approved []string, target string) bool {
	fold := runtime.GOOS == "windows" || runtime.GOOS == "darwin"
	t := filepath.Clean(target)
	for _, a := range approved {
		a = filepath.Clean(a)
		if fold {
			if strings.EqualFold(t, a) || strings.HasPrefix(strings.ToLower(t), strings.ToLower(strings.TrimRight(a, `\/`))+string(os.PathSeparator)) {
				return true
			}
			continue
		}
		if t == a || strings.HasPrefix(t, strings.TrimRight(a, "/")+"/") {
			return true
		}
	}
	return false
}
