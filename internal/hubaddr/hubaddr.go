// Package hubaddr holds the rules for hub addresses that the desktop app and the agent share:
// hubs are reached over https, and plain http is only for a hub on this computer.
package hubaddr

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
)

// AllowInsecureEnv, set to "1", allows plain http to any address. It exists for testing, e.g.
// a phone on the LAN talking to a development hub, and is never set by Ourchive itself.
const AllowInsecureEnv = "OURCHIVE_ALLOW_INSECURE_HUBS"

// ErrInsecure is returned for a plain http address that isn't on this computer.
var ErrInsecure = errors.New("plain http is only allowed for a hub on this computer")

// IsLoopbackHost reports whether host is this computer: localhost, *.localhost or a loopback IP.
// host has no port; use url.URL.Hostname().
func IsLoopbackHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// AllowInsecure reports whether AllowInsecureEnv is set.
func AllowInsecure() bool { return os.Getenv(AllowInsecureEnv) == "1" }

// CheckTransport accepts https, and http only for this computer (or anywhere when AllowInsecure).
// The error wraps ErrInsecure and says what to use instead.
func CheckTransport(u *url.URL) error {
	switch strings.ToLower(u.Scheme) {
	case "https":
		return nil
	case "http":
		if IsLoopbackHost(u.Hostname()) || AllowInsecure() {
			return nil
		}
		return fmt.Errorf("%w: use https://%s (or set %s=1 to allow it for testing)", ErrInsecure, u.Host, AllowInsecureEnv)
	default:
		return fmt.Errorf("hub address must start with https:// (or http:// on this computer), not %q", u.Scheme+"://")
	}
}
