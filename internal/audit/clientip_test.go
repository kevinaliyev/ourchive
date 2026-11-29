package audit

import (
	"net/http/httptest"
	"testing"
)

func TestClientIPTrustsOnlyTheProxy(t *testing.T) {
	trusted := parseTrusted("")
	cases := []struct {
		name, remote, xff, xri, want string
	}{
		{"direct client ignores forged header", "203.0.113.9:5000", "1.2.3.4", "", "203.0.113.9"},
		{"proxy on loopback", "127.0.0.1:5000", "198.51.100.7", "", "198.51.100.7"},
		{"forged leftmost entry is skipped", "127.0.0.1:5000", "1.2.3.4, 198.51.100.7", "", "198.51.100.7"},
		{"trusted hops are skipped", "172.18.0.3:5000", "198.51.100.7, 10.0.0.2", "", "198.51.100.7"},
		{"only trusted hops", "127.0.0.1:5000", "10.0.0.2", "", "127.0.0.1"},
		{"x-real-ip from the proxy", "127.0.0.1:5000", "", "198.51.100.8", "198.51.100.8"},
		{"garbled header", "127.0.0.1:5000", "not-an-ip", "", "127.0.0.1"},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		if c.xri != "" {
			r.Header.Set("X-Real-IP", c.xri)
		}
		if got := clientIP(r, trusted); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	none := parseTrusted("none")
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "127.0.0.1:5000"
	r.Header.Set("X-Forwarded-For", "198.51.100.7")
	if got := clientIP(r, none); got != "127.0.0.1" {
		t.Errorf("none: got %q", got)
	}
	custom := parseTrusted("203.0.113.0/24, 2001:db8::1")
	r.RemoteAddr = "203.0.113.5:1"
	if got := clientIP(r, custom); got != "198.51.100.7" {
		t.Errorf("custom: got %q", got)
	}
}
