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

// TestRecordMountHealth: the hub stores what the agent reports, stamps the time only when the
// status changes, ignores unknown values and other nodes' mounts, and lists the stored status.
func TestRecordMountHealth(t *testing.T) {
	ctx := context.Background()
	store, err := db.OpenSQLite(ctx, filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer store.Close()
	owner, err := auth.NewService(store).SetupHostAdmin(ctx, "ru@ourchive.local", "ru", "Ru", "supersecret99")
	if err != nil {
		t.Fatal(err)
	}
	broker := NewBroker(store)
	tok, _, err := broker.CreateEnrollToken(ctx, owner.ID, "songbird")
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	node, err := broker.EnrollNode(ctx, protocol.EnrollRequest{Token: tok, PublicKey: base64.StdEncoding.EncodeToString(pub), OS: "windows", Arch: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := store.DB.ExecContext(ctx, `INSERT INTO mounts (id, node_id, name, local_path, enabled, created_at) VALUES ('m1', ?, 'Clips', 'D:\Clips', 1, ?)`, node.NodeID, now); err != nil {
		t.Fatal(err)
	}
	read := func() (status, detail, changed string) {
		t.Helper()
		var at *string
		if err := store.DB.QueryRowContext(ctx, `SELECT status, status_detail, status_changed_at FROM mounts WHERE id = 'm1'`).Scan(&status, &detail, &at); err != nil {
			t.Fatal(err)
		}
		if at != nil {
			changed = *at
		}
		return
	}

	broker.recordMountHealth(node.NodeID, []protocol.FolderMount{{ID: "m1", Health: "unavailable", HealthDetail: "drive D: is not connected"}})
	st, detail, since := read()
	if st != "unavailable" || detail != "drive D: is not connected" || since == "" {
		t.Fatalf("after unavailable: %q %q %q", st, detail, since)
	}

	// The same status again keeps "since"; unknown statuses and other nodes change nothing.
	if _, err := store.DB.ExecContext(ctx, `UPDATE mounts SET status_changed_at = '2000-01-01T00:00:00Z' WHERE id = 'm1'`); err != nil {
		t.Fatal(err)
	}
	broker.recordMountHealth(node.NodeID, []protocol.FolderMount{{ID: "m1", Health: "unavailable", HealthDetail: "still gone"}})
	broker.recordMountHealth(node.NodeID, []protocol.FolderMount{{ID: "m1", Health: "exploded"}})
	broker.recordMountHealth("another-node", []protocol.FolderMount{{ID: "m1", Health: "ok"}})
	if st, detail, since := read(); st != "unavailable" || detail != "still gone" || since != "2000-01-01T00:00:00Z" {
		t.Fatalf("after repeats: %q %q %q", st, detail, since)
	}

	broker.recordMountHealth(node.NodeID, []protocol.FolderMount{{ID: "m1", Health: "ok"}})
	if st, _, since := read(); st != "ok" || since == "2000-01-01T00:00:00Z" {
		t.Fatalf("after recovery: %q since %q", st, since)
	}
	mounts, err := broker.ListMounts(ctx, node.NodeID)
	if err != nil || len(mounts) != 1 || mounts[0].Health != "ok" || mounts[0].HealthSince == "" {
		t.Fatalf("ListMounts: %+v, %v", mounts, err)
	}
}
