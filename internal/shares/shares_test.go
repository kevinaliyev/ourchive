package shares

import (
	"archive/zip"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ourchive/ourchive/internal/auth"
	"github.com/ourchive/ourchive/internal/db"
	"github.com/ourchive/ourchive/internal/tunnel"
	"github.com/ourchive/ourchive/internal/vfs"
	"github.com/ourchive/ourchive/pkg/protocol"
)

func TestShareLinksEmbedPasswordAndZipStreaming(t *testing.T) {
	ctx := context.Background()
	store, err := db.OpenSQLite(ctx, filepath.Join(t.TempDir(), "shares.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer store.Close()

	authSvc := auth.NewService(store)
	u, err := authSvc.SetupHostAdmin(ctx, "ru@ourchive.local", "ru", "Ru", "password123")
	if err != nil {
		t.Fatalf("SetupHostAdmin: %v", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO nodes (id, owner_id, display_name, created_at) VALUES ('n1', ?, 'songbird', ?)`, u.ID, now)
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO mounts (id, node_id, name, local_path, enabled, created_at) VALUES ('m1', 'n1', 'Clips', 'C:\Clips', 1, ?)`, now)

	broker := tunnel.NewBroker(store)
	svc := NewService(store, broker, nil, "http://s.localhost:8080", t.TempDir())
	handler := svc.ShareHandler()

	// 1. Create public video share link -> verify OpenGraph & oEmbed tags
	link, err := svc.Create(ctx, CreateRequest{
		NodeID:    "n1",
		MountID:   "m1",
		RelPath:   "raid/boss.mp4",
		Title:     "Boss Kill",
		MimeType:  "video/mp4",
		SizeBytes: 5_000_000,
	}, u.ID)
	if err != nil {
		t.Fatalf("Create share: %v", err)
	}

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://s.localhost:8080/"+link.Slug, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	htmlBody := rec.Body.String()
	if !strings.Contains(htmlBody, `property="og:video"`) || !strings.Contains(htmlBody, `application/json+oembed`) {
		t.Fatalf("expected OpenGraph video & oEmbed tags in HTML")
	}
	if rec.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
		t.Fatalf("expected X-Robots-Tag noindex, nofollow")
	}

	// 2. Password-protected share link -> must prompt before showing media
	pwLink, err := svc.Create(ctx, CreateRequest{
		NodeID:   "n1",
		MountID:  "m1",
		RelPath:  "secret.png",
		Title:    "Secret",
		MimeType: "image/png",
		Password: "letmein99",
		MaxViews: 2,
	}, u.ID)
	if err != nil {
		t.Fatalf("Create password share: %v", err)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://s.localhost:8080/"+pwLink.Slug, nil))
	if !strings.Contains(rec.Body.String(), "password protected") {
		t.Fatalf("expected password prompt for locked share")
	}

	// Unlock with valid password
	form := url.Values{"password": {"letmein99"}}
	unlockReq := httptest.NewRequest(http.MethodPost, "http://s.localhost:8080/"+pwLink.Slug+"/unlock", strings.NewReader(form.Encode()))
	unlockReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, unlockReq)
	if rec.Code != http.StatusSeeOther || len(rec.Result().Cookies()) == 0 {
		t.Fatalf("expected redirect + unlock cookie, got %d", rec.Code)
	}

	// 3. Verify Agent on-the-fly streaming ZIP produces a valid readable ZIP
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "bundle", "sub"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "bundle", "readme.txt"), []byte("hello zip"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "bundle", "sub", "data.txt"), []byte("nested"), 0o644)

	vfsSrv := vfs.NewAgentServer(func() vfs.ConfigSnapshot {
		return vfs.ConfigSnapshot{
			Mounts: []protocol.FolderMount{{ID: "m1", Name: "Docs", LocalPath: dir, Enabled: true}},
		}
	}, nil)
	zipRec := httptest.NewRecorder()
	vfsSrv.ServeHTTP(zipRec, httptest.NewRequest(http.MethodGet, "/vfs/m1/zip?path=bundle", nil))
	if zipRec.Code != http.StatusOK {
		t.Fatalf("zip expected 200, got %d", zipRec.Code)
	}
	zr, err := zip.NewReader(bytes.NewReader(zipRec.Body.Bytes()), int64(zipRec.Body.Len()))
	if err != nil {
		t.Fatalf("invalid zip output: %v", err)
	}
	if len(zr.File) != 2 {
		t.Fatalf("expected 2 files in zip, got %d", len(zr.File))
	}
}

func TestShareMaxViewsCaseTrailingSlashAndRedirects(t *testing.T) {
	ctx := context.Background()
	store, err := db.OpenSQLite(ctx, filepath.Join(t.TempDir(), "shares2.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer store.Close()

	authSvc := auth.NewService(store)
	u, err := authSvc.SetupHostAdmin(ctx, "ru@ourchive.local", "ru", "Ru", "password123")
	if err != nil {
		t.Fatalf("SetupHostAdmin: %v", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO nodes (id, owner_id, display_name, created_at) VALUES ('n1', ?, 'songbird', ?)`, u.ID, now)
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO mounts (id, node_id, name, local_path, enabled, created_at) VALUES ('m1', 'n1', 'Clips', 'C:\Clips', 1, ?)`, now)

	broker := tunnel.NewBroker(store)
	svc := NewService(store, broker, nil, "https://s.archive.example", t.TempDir())
	handler := svc.ShareHandler()

	// 1. Custom slug with uppercase, MaxViews = 1
	link, err := svc.Create(ctx, CreateRequest{
		NodeID:     "n1",
		MountID:    "m1",
		RelPath:    "clip.mp4",
		Title:      "One Shot",
		MimeType:   "video/mp4",
		CustomSlug: "MyClip",
		MaxViews:   1,
	}, u.ID)
	if err != nil {
		t.Fatalf("Create share: %v", err)
	}

	// Trailing slash redirects to canonical path.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://s.archive.example/MyClip/", nil))
	if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/MyClip" {
		t.Fatalf("trailing slash: got %d location=%q", rec.Code, rec.Header().Get("Location"))
	}

	// Case-insensitive lookup works, renders relative media paths, and issues a view cookie.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://s.archive.example/myclip", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("case-insensitive GET expected 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `src="/MyClip/thumb.webp"`) {
		t.Fatalf("expected relative thumb path in share page HTML")
	}
	if !strings.Contains(rec.Body.String(), `content="https://s.archive.example/MyClip/raw"`) {
		t.Fatalf("expected https OG tag derived from shareBaseURL fallback")
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("expected view cookie on share page load")
	}

	// With the view cookie, /raw does NOT return 410 Gone even though MaxViews=1 was consumed
	// (node is offline in this unit test so it reaches 503 Service Unavailable, past the expiry check).
	rawReq := httptest.NewRequest(http.MethodGet, "http://s.archive.example/"+link.Slug+"/raw", nil)
	for _, c := range cookies {
		rawReq.AddCookie(c)
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, rawReq)
	if rec.Code == http.StatusGone {
		t.Fatalf("expected /raw with view cookie to survive MaxViews=1, got 410 Gone")
	}

	// Without the view cookie, a second visitor gets 410 Gone.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://s.archive.example/"+link.Slug+"/raw", nil))
	if rec.Code != http.StatusGone {
		t.Fatalf("expected 410 Gone for second visitor without view cookie, got %d", rec.Code)
	}

	// 2. Password-protected direct /raw browser navigation redirects to unlock page instead of raw 401.
	pwLink, err := svc.Create(ctx, CreateRequest{
		NodeID:   "n1",
		MountID:  "m1",
		RelPath:  "doc.pdf",
		Title:    "Locked Doc",
		MimeType: "application/pdf",
		Password: "secret",
	}, u.ID)
	if err != nil {
		t.Fatalf("Create pw share: %v", err)
	}
	navReq := httptest.NewRequest(http.MethodGet, "http://s.archive.example/"+pwLink.Slug+"/raw?download=1", nil)
	navReq.Header.Set("Accept", "text/html,application/xhtml+xml")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, navReq)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/"+pwLink.Slug {
		t.Fatalf("expected browser navigation to locked /raw to redirect to /%s, got %d loc=%q", pwLink.Slug, rec.Code, rec.Header().Get("Location"))
	}
}
