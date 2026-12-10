package main

import "testing"

func TestResolveShareConfig(t *testing.T) {
	cases := []struct {
		name     string
		addr     string
		envHost  string
		envURL   string
		wantHost string
		wantURL  string
	}{
		{
			name:     "defaults with colon addr",
			addr:     ":8080",
			wantHost: "s.localhost",
			wantURL:  "http://s.localhost:8080",
		},
		{
			name:     "defaults with loopback ip addr",
			addr:     "127.0.0.1:8080",
			wantHost: "s.localhost",
			wantURL:  "http://s.localhost:8080",
		},
		{
			name:     "url only derives host",
			addr:     ":8080",
			envURL:   "https://s.archive.example/",
			wantHost: "s.archive.example",
			wantURL:  "https://s.archive.example",
		},
		{
			name:     "host only with scheme and port normalizes and derives https url",
			addr:     ":8080",
			envHost:  "https://S.Archive.Example:8443/",
			wantHost: "s.archive.example",
			wantURL:  "https://s.archive.example",
		},
		{
			name:     "empty docker-compose https url falls back cleanly",
			addr:     ":8080",
			envHost:  "",
			envURL:   "https://",
			wantHost: "s.localhost",
			wantURL:  "http://s.localhost:8080",
		},
		{
			name:     "both set explicitly",
			addr:     ":8080",
			envHost:  "s.myhub.net",
			envURL:   "https://s.myhub.net",
			wantHost: "s.myhub.net",
			wantURL:  "https://s.myhub.net",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotHost, gotURL := resolveShareConfig(tc.addr, tc.envHost, tc.envURL)
			if gotHost != tc.wantHost || gotURL != tc.wantURL {
				t.Fatalf("resolveShareConfig(%q, %q, %q) = (%q, %q), want (%q, %q)",
					tc.addr, tc.envHost, tc.envURL, gotHost, gotURL, tc.wantHost, tc.wantURL)
			}
		})
	}
}
