package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ourchive/ourchive/internal/auth"
	"github.com/ourchive/ourchive/internal/clientidentity"
	"github.com/ourchive/ourchive/internal/identity"
)

// TestLinkNeedsRecentSignInAndCanBeUndone: an old session can't link an app identity to an
// account; the member sees what's linked and can unlink it, after which key sign-in stops.
func TestLinkNeedsRecentSignInAndCanBeUndone(t *testing.T) {
	ctx := context.Background()
	app, h := setupTestHub(t)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	u, err := app.authSvc.CreateUser(ctx, "ada@example.com", "Ada", "password1234", auth.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	old, _, err := app.authSvc.CreateSession(ctx, u.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.store.DB.ExecContext(ctx, `UPDATE sessions SET created_at = ? WHERE id = ?`,
		time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), auth.SessionKey(old)); err != nil {
		t.Fatal(err)
	}
	m, err := clientidentity.New(clientidentity.Options{Dir: t.TempDir(), DeviceName: "laptop", KDF: &identity.KDFParams{Memory: 64, Time: 1, Threads: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Create(clientidentity.CreateOptions{Profile: identity.Profile{DisplayName: "Ada", Email: "ada@example.com"}, Password: "correct horse battery staple"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Link(ctx, srv.URL, old); err == nil {
		t.Fatal("an hour-old session linked an app identity")
	}
	fresh, _, err := app.authSvc.CreateSession(ctx, u.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Link(ctx, srv.URL, fresh); err != nil {
		t.Fatalf("Link with a fresh session: %v", err)
	}

	call := func(method, path string) (int, map[string]any) {
		req, _ := http.NewRequest(method, srv.URL+path, nil)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: old})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	code, info := call("GET", "/api/auth/identity")
	if keys, _ := info["keys"].([]any); code != 200 || len(keys) != 1 {
		t.Fatalf("GET identity: %d %v", code, info)
	}
	if code, out := call("POST", "/api/auth/identity/unlink"); code != 200 || out["revoked_keys"] != float64(1) {
		t.Fatalf("unlink: %d %v", code, out)
	}
	if _, err := m.SignIn(ctx, srv.URL); err == nil {
		t.Fatal("key sign-in still works after unlinking")
	}
	if _, err := app.authSvc.GetSessionUser(ctx, old); err != nil {
		t.Fatalf("unlinking ended the member's password session: %v", err)
	}
}
