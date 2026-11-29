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
