package agentcore

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ourchive/ourchive/internal/agentstatus"
	"github.com/ourchive/ourchive/internal/auth"
	"github.com/ourchive/ourchive/internal/db"
	"github.com/ourchive/ourchive/internal/hosthealth"
	"github.com/ourchive/ourchive/internal/tunnel"
	"github.com/ourchive/ourchive/pkg/protocol"
)

// TestHostHealthOverTheRealTunnel runs host health against a real broker over the real tunnel:
// the share's status reaches the hub, the file pass gets the hub's references and stores its
// results there, and relink and removal (after the grace) change the hub's records.
func TestHostHealthOverTheRealTunnel(t *testing.T) {
	ctx := context.Background()
	store, err := db.OpenSQLite(ctx, filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	admin, err := auth.NewService(store).SetupHostAdmin(ctx, "ru@ourchive.local", "ru", "Ru", "supersecret99")
	if err != nil {
		t.Fatal(err)
	}
	broker := tunnel.NewBroker(store)
	var audited []protocol.MountAction
	broker.OnMountAction = func(_ context.Context, _ string, a protocol.MountAction) { audited = append(audited, a) }
	token, _, err := broker.CreateEnrollToken(ctx, admin.ID, "songbird")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "agent_control": tunnel.AgentControl})
	})
	mux.HandleFunc("POST /api/agent/enroll", func(w http.ResponseWriter, r *http.Request) {
		var req protocol.EnrollRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		res, err := broker.EnrollNode(r.Context(), req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(res)
	})
	mux.HandleFunc("GET /api/agent/tunnel", broker.HandleAgentTunnel)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// A fresh record, a quick first file pass.
	healthMu.Lock()
	oldTracker := healthRecord
	healthRecord = hosthealth.NewTracker()
	healthMu.Unlock()
	oldDelay := filePassDelay
	filePassDelay = 50 * time.Millisecond
	t.Cleanup(func() {
		healthMu.Lock()
		healthRecord = oldTracker
		healthMu.Unlock()
		filePassDelay = oldDelay
		SetMissingGrace(nil)
	})

	cfgPath := filepath.Join(t.TempDir(), "hubs", "test.json")
	res, err := Enroll(ctx, EnrollOptions{HubURL: srv.URL, Token: token, Name: "songbird", ConfigPath: cfgPath})
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(t.TempDir(), "Clips")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "a.mp4"), []byte("frames"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ApproveFolder(cfgPath, folder); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.DB.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO mounts (id, node_id, name, local_path, enabled, created_at) VALUES ('m1', ?, 'Clips', ?, 1, ?)`, res.NodeID, folder, now)
	exec(`INSERT INTO share_links (slug, node_id, mount_id, rel_path, title, created_by, created_at) VALUES ('clip', ?, 'm1', 'a.mp4', 'A clip', ?, ?)`, res.NodeID, admin.ID, now)

	caps := protocol.ComputeCapabilities{}
	r := New(Options{ConfigPaths: []string{cfgPath}, MaxRetries: 2, InitialBackoff: 5 * time.Millisecond, MaxBackoff: 10 * time.Millisecond, Compute: &caps})
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { _ = r.Run(runCtx); close(done) }()
	defer func() {
		cancel()
		<-done
	}()
	waitForState(t, r, srv.URL, agentstatus.StateConnected)

	waitFor := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	mountStatus := func() (status, path string) {
		_ = store.DB.QueryRowContext(ctx, `SELECT status, local_path FROM mounts WHERE id = 'm1'`).Scan(&status, &path)
		return
	}
	waitFor("the share to be reported ok", func() bool { s, _ := mountStatus(); return s == "ok" })
	waitFor("the file pass to store the link's hash", func() bool {
		var st, hash string
		_ = store.DB.QueryRowContext(ctx, `SELECT status, fast_hash FROM share_links WHERE slug = 'clip'`).Scan(&st, &hash)
		return st == "ok" && hash != ""
	})
	hub := NormalizeHubURL(srv.URL)
	if rep := r.HostHealth(); len(rep.Hubs) != 1 || !rep.Hubs[0].Connected || !rep.Hubs[0].HubActions || rep.Hubs[0].LastFileCheck == nil {
		t.Fatalf("page: %+v", rep.Hubs)
	}

	// The folder is renamed: missing on the hub too; relinking it there fixes both.
	renamed := folder + " 2026"
	renameSoon(t, folder, renamed)
	liveLink(hub).recheck()
	waitFor("the hub to hear it's missing", func() bool { s, _ := mountStatus(); return s == "missing" })
	if _, err := r.HostHealthAction(ctx, hosthealth.ActionRequest{HubURL: hub, MountID: "m1", Action: hosthealth.ActionRelink, Path: renamed}); err != nil {
		t.Fatal(err)
	}
	waitFor("the relinked share to be ok", func() bool {
		s, p := mountStatus()
		want, _ := normalizeLocalPath(renamed)
		return s == "ok" && p == want
	})

	// Gone again: removal is refused until the grace has passed, then removes the record only.
	gone := renamed + " (old)"
	renameSoon(t, renamed, gone)
	liveLink(hub).recheck()
	waitFor("missing again", func() bool { s, _ := mountStatus(); return s == "missing" })
	waitFor("the page to show it missing", func() bool {
		s, ok := healthTracker().Share(hub, "m1")
		return ok && s.Status == hosthealth.StatusMissing
	})
	if _, err := r.HostHealthAction(ctx, hosthealth.ActionRequest{HubURL: hub, MountID: "m1", Action: hosthealth.ActionRemove}); err == nil {
		t.Fatal("removed before the grace")
	}
	SetMissingGrace(func() time.Duration { return time.Nanosecond })
	if _, err := r.HostHealthAction(ctx, hosthealth.ActionRequest{HubURL: hub, MountID: "m1", Action: hosthealth.ActionRemove}); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM mounts WHERE id = 'm1'`).Scan(&n)
	if n != 0 {
		t.Fatal("the share is still on the hub")
	}
	if _, err := os.Stat(filepath.Join(gone, "a.mp4")); err != nil {
		t.Fatalf("the files on disk were touched: %v", err)
	}
	if len(audited) != 2 || audited[0].Action != protocol.MountRelink || audited[1].Action != protocol.MountRemove {
		t.Fatalf("audited: %+v", audited)
	}
}

// renameSoon renames a folder, retrying briefly: on Windows another process (an antivirus scan,
// the search indexer) can hold a file in a folder that was just written to, and the rename is
// refused until it lets go.
func renameSoon(t *testing.T, from, to string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := os.Rename(from, to)
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
