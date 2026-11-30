package tunnel

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"path/filepath"
	"testing"
	"time"

	"github.com/ourchive/ourchive/internal/auth"
	"github.com/ourchive/ourchive/internal/db"
	"github.com/ourchive/ourchive/pkg/protocol"
)

// TestHostHealthControl: a machine sees only its own references, its file results land on its
// own share links and tags, and owner actions touch only its own shares.
func TestHostHealthControl(t *testing.T) {
	ctx := context.Background()
	store, err := db.OpenSQLite(ctx, filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	owner, err := auth.NewService(store).SetupHostAdmin(ctx, "ru@ourchive.local", "ru", "Ru", "supersecret99")
	if err != nil {
		t.Fatal(err)
	}
	broker := NewBroker(store)
	enroll := func(name string) string {
		tok, _, err := broker.CreateEnrollToken(ctx, owner.ID, name)
		if err != nil {
			t.Fatal(err)
		}
		pub, _, _ := ed25519.GenerateKey(rand.Reader)
		n, err := broker.EnrollNode(ctx, protocol.EnrollRequest{Token: tok, PublicKey: base64.StdEncoding.EncodeToString(pub), OS: "windows", Arch: "amd64"})
		if err != nil {
			t.Fatal(err)
		}
		return n.NodeID
	}
	mine, other := enroll("songbird"), enroll("kestrel")
	now := time.Now().UTC()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.DB.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	ts := now.Format(time.RFC3339)
	exec(`INSERT INTO mounts (id, node_id, name, local_path, enabled, created_at) VALUES ('m1', ?, 'Clips', 'D:\Clips', 1, ?)`, mine, ts)
	exec(`INSERT INTO mounts (id, node_id, name, local_path, enabled, created_at) VALUES ('m2', ?, 'Theirs', 'E:\X', 1, ?)`, other, ts)
	exec(`INSERT INTO share_links (slug, node_id, mount_id, rel_path, title, fast_hash, size_bytes, created_by, created_at) VALUES ('live', ?, 'm1', 'a.mp4', 'A clip', 'h1', 5, ?, ?)`, mine, owner.ID, ts)
	exec(`INSERT INTO share_links (slug, node_id, mount_id, rel_path, title, created_by, created_at, expires_at) VALUES ('expired', ?, 'm1', 'b.mp4', 'Old', ?, ?, ?)`, mine, owner.ID, ts, now.Add(-time.Hour).Format(time.RFC3339))
	exec(`INSERT INTO share_links (slug, node_id, mount_id, rel_path, title, created_by, created_at) VALUES ('theirs', ?, 'm2', 'x.mp4', 'Theirs', ?, ?)`, other, owner.ID, ts)
	exec(`INSERT INTO tags (id, slug, created_by, created_at) VALUES ('t1', 'favourites', ?, ?)`, owner.ID, ts)
	exec(`INSERT INTO tagged_items (id, tag_id, node_id, mount_id, rel_path, is_dir, created_by, created_at) VALUES ('ti1', 't1', ?, 'm1', 'albums', 1, ?, ?)`, mine, owner.ID, ts)

	refs, err := broker.fileRefs(ctx, mine)
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 2 || refs[0].ID != "live" || refs[0].FastHash != "h1" || refs[0].Label != "A clip" ||
		refs[1].Kind != "tag" || refs[1].ID != "ti1" || !refs[1].IsDir || refs[1].Label != "favourites" {
		t.Fatalf("refs: %+v", refs)
	}

	// File results: statuses and an accepted hash land on this machine's rows only.
	broker.recordFileHealth(ctx, mine, []protocol.FileHealth{
		{Kind: "share", ID: "live", MountID: "m1", Status: "ok", FastHash: "h2", SizeBytes: 9},
		{Kind: "tag", ID: "ti1", MountID: "m1", Status: "moved", NewPath: "photos/albums"},
		{Kind: "share", ID: "theirs", MountID: "m2", Status: "missing"},
		{Kind: "share", ID: "live", MountID: "m1", Status: "exploded"},
	})
	var st, detail, hash string
	var size int64
	_ = store.DB.QueryRowContext(ctx, `SELECT status, fast_hash, size_bytes FROM share_links WHERE slug = 'live'`).Scan(&st, &hash, &size)
	if st != "ok" || hash != "h2" || size != 9 {
		t.Fatalf("live link: %q %q %d", st, hash, size)
	}
	_ = store.DB.QueryRowContext(ctx, `SELECT status, status_detail FROM tagged_items WHERE id = 'ti1'`).Scan(&st, &detail)
	if st != "moved" || detail != "moved to photos/albums" {
		t.Fatalf("tag: %q %q", st, detail)
	}
	_ = store.DB.QueryRowContext(ctx, `SELECT status FROM share_links WHERE slug = 'theirs'`).Scan(&st)
	if st != "ok" {
		t.Fatalf("another machine's link changed: %q", st)
	}

	// Repoint follows the move, only inside the share.
	if err := broker.applyMountAction(ctx, mine, protocol.MountAction{Action: protocol.MountRepoint, MountID: "m1", RefKind: "tag", RefID: "ti1", NewPath: "../escape"}); err == nil {
		t.Fatal("repoint left the share")
	}
	if err := broker.applyMountAction(ctx, mine, protocol.MountAction{Action: protocol.MountRepoint, MountID: "m1", RefKind: "tag", RefID: "ti1", NewPath: "photos/albums"}); err != nil {
		t.Fatal(err)
	}
	var rel string
	_ = store.DB.QueryRowContext(ctx, `SELECT rel_path, status FROM tagged_items WHERE id = 'ti1'`).Scan(&rel, &st)
	if rel != "photos/albums" || st != "ok" {
		t.Fatalf("repointed tag: %q %q", rel, st)
	}

	// Relink and remove: own shares only.
	if err := broker.applyMountAction(ctx, mine, protocol.MountAction{Action: protocol.MountRelink, MountID: "m2", LocalPath: `C:\steal`}); err != errNoSuchShare {
		t.Fatalf("relinked another machine's share: %v", err)
	}
	if err := broker.applyMountAction(ctx, mine, protocol.MountAction{Action: protocol.MountRelink, MountID: "m1", LocalPath: `F:\Clips`}); err != nil {
		t.Fatal(err)
	}
	var lp string
	_ = store.DB.QueryRowContext(ctx, `SELECT local_path FROM mounts WHERE id = 'm1'`).Scan(&lp)
	if lp != `F:\Clips` {
		t.Fatalf("relinked path: %q", lp)
	}
	if err := broker.applyMountAction(ctx, mine, protocol.MountAction{Action: protocol.MountRemove, MountID: "m2"}); err != errNoSuchShare {
		t.Fatalf("removed another machine's share: %v", err)
	}
	if err := broker.applyMountAction(ctx, mine, protocol.MountAction{Action: protocol.MountRemove, MountID: "m1"}); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM mounts WHERE id IN ('m1', 'm2')`).Scan(&n)
	if n != 1 {
		t.Fatalf("mounts left: %d", n)
	}
}
