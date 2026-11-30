package main

import (
	"strings"
	"testing"
)

// The log keeps which hub a link was for, never its one-time sign-in code or invite.
func TestLogArgsHidesLinkSecrets(t *testing.T) {
	got := logArgs([]string{
		"--background",
		"ourchive://auth/?code=SECRETCODE&hub=http%3A%2F%2Flocalhost%3A8080&state=SECRETSTATE",
		"ourchive://join?hub=https://hub.example&invite=SECRETINVITE#SECRETFRAGMENT",
		"OURCHIVE://open",
	})
	joined := strings.Join(got, " ")
	for _, secret := range []string{"SECRETCODE", "SECRETSTATE", "SECRETINVITE", "SECRETFRAGMENT"} {
		if strings.Contains(joined, secret) {
			t.Fatalf("%s reached the log: %q", secret, got)
		}
	}
	if got[0] != "--background" || got[3] != "OURCHIVE://open" {
		t.Fatalf("other arguments changed: %q", got)
	}
	if !strings.Contains(got[1], "localhost%3A8080") || !strings.Contains(got[2], "hub.example") {
		t.Fatalf("the hub went missing: %q", got)
	}
}
