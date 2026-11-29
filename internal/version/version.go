// Package version is the one version of Ourchive: the hub reports it in /api/health, the agent
// in `ourchive-agent version` and to the updater, and the desktop app in its account menu, so the
// app can tell when it and a hub differ. Release builds stamp it:
//
//	go build -ldflags "-X github.com/ourchive/ourchive/internal/version.Version=v0.4.0"
package version

// Version is "0.3.0-dev" in development builds.
var Version = "0.3.0-dev"
