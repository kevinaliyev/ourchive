package agentcore

import "testing"

func TestDeviceUploadCapIsSplitAcrossLiveHubs(t *testing.T) {
	t.Cleanup(func() { SetDeviceUploadCap(nil) })
	joinCapPlan("https://a", 0)
	joinCapPlan("https://b", 0)
	t.Cleanup(func() { leaveCapPlan("https://a"); leaveCapPlan("https://b") })

	if got := effectiveUploadCap("https://a", 0); got != 0 {
		t.Fatalf("no device cap: %d", got)
	}
	cap := 10
	SetDeviceUploadCap(func() int { return cap })
	if a, b := effectiveUploadCap("https://a", 0), effectiveUploadCap("https://b", 0); a != 5 || b != 5 {
		t.Fatalf("10 Mbps over two hubs: %d, %d", a, b)
	}
	setHubCap("https://a", 2)
	if a, b := effectiveUploadCap("https://a", 2), effectiveUploadCap("https://b", 0); a != 2 || b != 8 {
		t.Fatalf("a capped at 2: %d, %d", a, b)
	}
	leaveCapPlan("https://a")
	if b := effectiveUploadCap("https://b", 0); b != 10 {
		t.Fatalf("b alone: %d", b)
	}
	joinCapPlan("https://a", 2)
	cap = 0
	if a := effectiveUploadCap("https://a", 2); a != 2 {
		t.Fatalf("device cap removed: %d", a)
	}
}
