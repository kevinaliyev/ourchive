package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHSTSOnlyOverHTTPS(t *testing.T) {
	cases := []struct {
		name  string
		proto string
		want  bool
	}{
		{"plain http (local dev)", "", false},
		{"behind a TLS proxy", "https", true},
		{"proxy says http", "http", false},
	}
	for _, c := range cases {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		if c.proto != "" {
			r.Header.Set("X-Forwarded-Proto", c.proto)
		}
		w := httptest.NewRecorder()
		setBaselineHeaders(w, r)
		if got := w.Header().Get("Strict-Transport-Security") != ""; got != c.want {
			t.Errorf("%s: HSTS sent = %v, want %v", c.name, got, c.want)
		}
		if w.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: baseline headers missing", c.name)
		}
	}
}
