package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ourchive/ourchive/internal/auth"
)

func TestBlockedCrossOrigin(t *testing.T) {
	cases := []struct {
		method, path, site string
		blocked            bool
	}{
		{"POST", "/api/invites", "cross-site", true},
		{"POST", "/api/invites", "same-site", true}, // a sibling subdomain, e.g. the share host
		{"DELETE", "/api/nodes/x", "same-site", true},
		{"POST", "/api/invites", "same-origin", false},
		{"POST", "/api/invites", "none", false},
		{"POST", "/api/agent/enroll", "", false}, // the agent sends no fetch metadata
		{"GET", "/api/nodes", "cross-site", false},
		{"POST", "/slug/unlock", "cross-site", false}, // not the API
	}
	for _, c := range cases {
		r := httptest.NewRequest(c.method, c.path, nil)
		if c.site != "" {
			r.Header.Set("Sec-Fetch-Site", c.site)
		}
		if got := blockedCrossOrigin(r); got != c.blocked {
			t.Errorf("%s %s (%s): blocked=%v, want %v", c.method, c.path, c.site, got, c.blocked)
		}
	}
}

func TestThumbContentTypeOnlyImages(t *testing.T) {
	for raw, want := range map[string]bool{
		"image/webp":               true,
		"image/jpeg":               true,
		"image/png; charset=x":     true,
		"text/html":                false,
		"text/html; charset=utf-8": false,
		"image/svg+xml":            false,
		"application/xhtml+xml":    false,
		"":                         false,
	} {
		if _, ok := thumbContentType(raw); ok != want {
			t.Errorf("%q: ok=%v, want %v", raw, ok, want)
		}
	}
}

func TestFirstRunSetupNeedsTheCode(t *testing.T) {
	app, h := setupTestHub(t)
	app.setupCode = "ABCDE-FGHJK"
	post := func(code string) int {
		body := `{"email":"admin@example.com","display_name":"Admin","password":"password1234","setup_code":"` + code + `"}`
		r := httptest.NewRequest("POST", "/api/auth/setup", strings.NewReader(body))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if code := post(""); code != http.StatusForbidden {
		t.Fatalf("no code: HTTP %d", code)
	}
	if code := post("ABCDE-XXXXX"); code != http.StatusForbidden {
		t.Fatalf("wrong code: HTTP %d", code)
	}
	if code := post("abcde fghjk"); code != http.StatusCreated {
		t.Fatalf("right code (any case, spaces): HTTP %d", code)
	}
	if c := newSetupCode(); len(c) != 11 || c[5] != '-' {
		t.Fatalf("setup code %q", c)
	}
}

func TestLocalPathsOnlyForOwners(t *testing.T) {
	ctx := context.Background()
	app, h := setupTestHub(t)
	owner, err := app.authSvc.SetupHostAdmin(ctx, "owner@example.com", "", "Owner", "password1234")
	if err != nil {
		t.Fatal(err)
	}
	other, err := app.authSvc.CreateUser(ctx, "other@example.com", "Other", "password1234", auth.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := app.store.DB.ExecContext(ctx, `INSERT INTO nodes (id, owner_id, display_name, public_key, status, os, arch, paused, upload_cap_mbps, allow_group_compute, capabilities_json, last_seen_at, created_at) VALUES ('n1', ?, 'pc', 'x', 'offline', 'windows', 'amd64', 0, 0, 0, '{}', ?, ?)`, owner.ID, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := app.store.DB.ExecContext(ctx, `INSERT INTO mounts (id, node_id, name, local_path, enabled, created_at) VALUES ('m1', 'n1', 'Photos', 'C:\Users\owner\Private\Photos', 1, ?)`, now); err != nil {
		t.Fatal(err)
	}
	list := func(userID string) string {
		sid, _, _ := app.authSvc.CreateSession(ctx, userID, time.Hour)
		r := httptest.NewRequest("GET", "/api/nodes", nil)
		r.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: sid})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Body.String()
	}
	if body := list(other.ID); strings.Contains(body, `Private`) || !strings.Contains(body, `"Photos"`) {
		t.Fatalf("another member's view: %s", body)
	}
	if body := list(owner.ID); !strings.Contains(body, `Private`) {
		t.Fatalf("the owner lost their own path: %s", body)
	}
}
