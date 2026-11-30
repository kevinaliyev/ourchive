package agentcore

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ourchive/ourchive/pkg/protocol"
)

func TestFolderApprovals(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "hub.json")
	photos := filepath.Join(dir, "Photos")
	secret := filepath.Join(dir, "Secret")
	for _, d := range []string{photos, filepath.Join(photos, "2026"), secret} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mounts := []protocol.FolderMount{
		{ID: "a", LocalPath: photos, Enabled: true},
		{ID: "b", LocalPath: filepath.Join(photos, "2026"), Enabled: true},
		{ID: "c", LocalPath: secret, Enabled: true},
	}
	state := func(ms []protocol.FolderMount) map[string]bool {
		out := map[string]bool{}
		for _, m := range ms {
			out[m.ID] = !m.Rejected
			if m.NeedsApproval != (m.Rejected && m.RejectMsg == NotApprovedMsg) {
				t.Fatalf("%s: needs_approval=%v with reject %q", m.ID, m.NeedsApproval, m.RejectMsg)
			}
		}
		return out
	}

	// Nothing approved: a hub can't share anything.
	if got := state(validateMounts(mounts, nil, nil)); got["a"] || got["b"] || got["c"] {
		t.Fatalf("unapproved folders served: %v", got)
	}

	// An upgrade approves what the config already shared, once.
	cfgMounts := []protocol.FolderMount{{ID: "a", LocalPath: photos}}
	approved := seedApprovals(cfgPath, cfgMounts)
	if got := state(validateMounts(mounts, nil, approved)); !got["a"] || !got["b"] || got["c"] {
		t.Fatalf("after seeding Photos: %v (a subfolder of an approved folder is fine; Secret isn't)", got)
	}
	if again := seedApprovals(cfgPath, mounts); len(again) != 1 {
		t.Fatalf("seeding twice must not approve the hub's later folders: %v", again)
	}

	// Approving on the machine (picker, app or CLI) lets the folder through.
	if err := ApproveFolder(cfgPath, secret); err != nil {
		t.Fatal(err)
	}
	if err := ApproveFolder(cfgPath, filepath.Join(photos, "2026")); err != nil { // already covered
		t.Fatal(err)
	}
	folders, _, _ := LoadApprovals(cfgPath)
	if len(folders) != 2 {
		t.Fatalf("approvals: %v", folders)
	}
	if got := state(validateMounts(mounts, nil, currentApprovals(cfgPath))); !got["a"] || !got["b"] || !got["c"] {
		t.Fatalf("after approving Secret: %v", got)
	}

	// Approvals are per hub config.
	other := filepath.Join(dir, "other.json")
	if got := state(validateMounts(mounts, nil, currentApprovals(other))); got["a"] || got["c"] {
		t.Fatalf("another hub's approvals leaked: %v", got)
	}

	// An --allow-dir is the owner's own consent, and still limits approved folders.
	if got := state(validateMounts(mounts, []string{photos}, nil)); !got["a"] || !got["b"] || got["c"] {
		t.Fatalf("allow-dir without approvals: %v", got)
	}
	if got := state(validateMounts(mounts, []string{photos}, currentApprovals(cfgPath))); got["c"] {
		t.Fatalf("an approved folder outside --allow-dir was served: %v", got)
	}

	// A look-alike sibling isn't inside an approved folder.
	sibling := photos + "-private"
	if err := os.MkdirAll(sibling, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := state(validateMounts([]protocol.FolderMount{{ID: "d", LocalPath: sibling, Enabled: true}}, nil, currentApprovals(cfgPath))); got["d"] {
		t.Fatal("Photos-private passed as inside Photos")
	}
}

func TestUnapprovedFolderIsNotMarked(t *testing.T) {
	dir := t.TempDir()
	out := withHealth("https://approvals.example", []protocol.FolderMount{{ID: "m", LocalPath: dir, Enabled: true, Rejected: true, NeedsApproval: true}}, false)
	if out[0].Health != "" {
		t.Fatalf("an unapproved folder was checked: %q", out[0].Health)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("an unapproved folder was written to: %v", entries)
	}
}

// `ourchive-agent approve` lists what still waits: a folder approved since the hub last pushed
// its settings (so its saved flag is stale) isn't listed again.
func TestWaitingApprovalSkipsApprovedFolders(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "hub.json")
	music := filepath.Join(dir, "Music")
	videos := filepath.Join(dir, "Videos")
	for _, d := range []string{music, filepath.Join(music, "Live"), videos} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	saved := []protocol.FolderMount{
		{ID: "a", Name: "music", LocalPath: music, NeedsApproval: true, Rejected: true},
		{ID: "b", Name: "live", LocalPath: filepath.Join(music, "Live"), NeedsApproval: true, Rejected: true},
		{ID: "c", Name: "videos", LocalPath: videos, NeedsApproval: true, Rejected: true},
		{ID: "d", Name: "served", LocalPath: dir},
	}
	if got := WaitingApproval(cfgPath, saved); len(got) != 3 {
		t.Fatalf("before approving: %v", got)
	}
	if err := ApproveFolder(cfgPath, music); err != nil {
		t.Fatal(err)
	}
	got := WaitingApproval(cfgPath, saved)
	if len(got) != 1 || got[0].ID != "c" {
		t.Fatalf("after approving Music (and so Music\\Live): %v", got)
	}
}

func TestSeedingSkipsWaitingShares(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "hub.json")
	got := seedApprovals(cfgPath, []protocol.FolderMount{
		{ID: "a", LocalPath: filepath.Join(dir, "ok")},
		{ID: "b", LocalPath: filepath.Join(dir, "waiting"), NeedsApproval: true, Rejected: true},
	})
	if len(got) != 1 {
		t.Fatalf("seeded %v; a waiting share must stay unapproved", got)
	}
}
