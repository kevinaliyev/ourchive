package hubaddr

import (
	"errors"
	"net/url"
	"testing"
)

func TestCheckTransport(t *testing.T) {
	cases := map[string]bool{ // address -> allowed
		"https://archive.example.com":  true,
		"http://localhost:8080":        true,
		"http://hub.localhost":         true,
		"http://127.0.0.1:8080":        true,
		"http://[::1]:8080":            true,
		"http://192.168.1.20:8080":     false,
		"http://nas.lan":               false,
		"http://localhost.example.com": false,
		"ftp://archive.example.com":    false,
	}
	for raw, want := range cases {
		u, _ := url.Parse(raw)
		if err := CheckTransport(u); (err == nil) != want {
			t.Errorf("CheckTransport(%s) = %v, want allowed=%v", raw, err, want)
		}
	}
	u, _ := url.Parse("http://nas.lan")
	if err := CheckTransport(u); !errors.Is(err, ErrInsecure) {
		t.Errorf("want ErrInsecure, got %v", err)
	}
	t.Setenv(AllowInsecureEnv, "1")
	if err := CheckTransport(u); err != nil {
		t.Errorf("with %s=1: %v", AllowInsecureEnv, err)
	}
}

func TestNormalizeDefaultsToHTTPOnlyOnThisComputer(t *testing.T) {
	cases := map[string]string{
		"localhost:5174":         "http://localhost:5174",
		"LOCALHOST:8080/":        "http://localhost:8080",
		"127.0.0.1:8080":         "http://127.0.0.1:8080",
		"[::1]:8080":             "http://[::1]:8080",
		"hub.localhost":          "http://hub.localhost",
		"https://localhost:8443": "https://localhost:8443",
		"archive.example.com":    "https://archive.example.com",
		"192.168.1.20:8080":      "https://192.168.1.20:8080",
		"localhost.example.com":  "https://localhost.example.com",
	}
	for in, want := range cases {
		got, err := Normalize(in)
		if err != nil || got != want {
			t.Errorf("Normalize(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	// Plain http anywhere else is refused unless explicitly allowed for testing.
	for _, in := range []string{"http://nas.lan:8080", "http://192.168.1.20:8080", "http://archive.example.com"} {
		if got, err := Normalize(in); !errors.Is(err, ErrInsecure) {
			t.Errorf("Normalize(%q) = %q, %v; want ErrInsecure", in, got, err)
		}
	}
	t.Setenv(AllowInsecureEnv, "1")
	if got, err := Normalize("http://nas.lan:8080"); err != nil || got != "http://nas.lan:8080" {
		t.Errorf("with %s=1: %q, %v", AllowInsecureEnv, got, err)
	}
}
