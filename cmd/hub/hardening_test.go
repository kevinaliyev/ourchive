package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
