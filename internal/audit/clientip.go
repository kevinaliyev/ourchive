package audit

import (
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
)

// TrustedProxiesEnv lists the addresses (CIDRs or single IPs, comma-separated) whose
// X-Forwarded-For and X-Real-IP headers are believed. "none" believes no one. Unset, loopback and
// private addresses are trusted: the hub is meant to be reachable only through its own proxy
// (Caddy on the same machine, or in the same Docker network).
const TrustedProxiesEnv = "OURCHIVE_TRUSTED_PROXIES"

var (
	trustedOnce     sync.Once
	trustedPrefixes []netip.Prefix
)

func defaultTrusted() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{"127.0.0.0/8", "::1/128", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7"} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

func parseTrusted(raw string) []netip.Prefix {
	raw = strings.TrimSpace(raw)
	switch strings.ToLower(raw) {
	case "":
		return defaultTrusted()
	case "none":
		return nil
	}
	var out []netip.Prefix
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if p, err := netip.ParsePrefix(part); err == nil {
			out = append(out, p.Masked())
			continue
		}
		if a, err := netip.ParseAddr(part); err == nil {
			out = append(out, netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()))
			continue
		}
		log.Printf("%s: ignoring %q (not an IP or CIDR)", TrustedProxiesEnv, part)
	}
	return out
}

func trusted() []netip.Prefix {
	trustedOnce.Do(func() { trustedPrefixes = parseTrusted(os.Getenv(TrustedProxiesEnv)) })
	return trustedPrefixes
}

func isTrusted(prefixes []netip.Prefix, ip string) bool {
	a, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil {
		return false
	}
	a = a.Unmap()
	for _, p := range prefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// ClientIP returns the address of the client that made r. Forwarding headers are believed only
// when the request came from a trusted proxy, and then X-Forwarded-For is read from the right,
// skipping trusted hops: the leftmost entries are whatever the client chose to send.
func ClientIP(r *http.Request) string {
	if r == nil {
		return ""
	}
	return clientIP(r, trusted())
}

func clientIP(r *http.Request, prefixes []netip.Prefix) string {
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		peer = r.RemoteAddr
	}
	if !isTrusted(prefixes, peer) {
		return peer
	}
	if xff := r.Header.Values("X-Forwarded-For"); len(xff) > 0 {
		hops := strings.Split(strings.Join(xff, ","), ",")
		for i := len(hops) - 1; i >= 0; i-- {
			hop := strings.TrimSpace(hops[i])
			if hop == "" {
				continue
			}
			if _, err := netip.ParseAddr(hop); err != nil {
				return peer // garbled header: fall back to the proxy itself
			}
			if !isTrusted(prefixes, hop) {
				return hop
			}
		}
	}
	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		if _, err := netip.ParseAddr(xri); err == nil {
			return xri
		}
	}
	return peer
}
