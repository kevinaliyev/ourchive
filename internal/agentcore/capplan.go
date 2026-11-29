package agentcore

import (
	"sync"

	"github.com/ourchive/ourchive/internal/usage"
)

// The device-wide upload cap (design §12): one cap for this machine, split between the hubs it is
// connected to right now (usage.SplitCap), never above a hub's own cap. Every connection in the
// process registers here, and its VFS server asks for its share on each transfer.
var (
	capMu      sync.Mutex
	deviceCap  func() int // Mbps, 0 = none
	hubCaps    = map[string]int{}
	activeHubs = map[string]int{} // hub URL -> live connections
)

// SetDeviceUploadCap installs where the device-wide cap comes from (the app's preferences, or
// the CLI's). nil means no device cap.
func SetDeviceUploadCap(f func() int) {
	capMu.Lock()
	defer capMu.Unlock()
	deviceCap = f
}

func joinCapPlan(hubURL string, hubCap int) {
	capMu.Lock()
	defer capMu.Unlock()
	activeHubs[hubURL]++
	hubCaps[hubURL] = hubCap
}

func leaveCapPlan(hubURL string) {
	capMu.Lock()
	defer capMu.Unlock()
	if activeHubs[hubURL]--; activeHubs[hubURL] <= 0 {
		delete(activeHubs, hubURL)
		delete(hubCaps, hubURL)
	}
}

func setHubCap(hubURL string, hubCap int) {
	capMu.Lock()
	defer capMu.Unlock()
	if _, ok := activeHubs[hubURL]; ok {
		hubCaps[hubURL] = hubCap
	}
}

// effectiveUploadCap is hubURL's share of the device cap (or its own cap, with no device cap).
func effectiveUploadCap(hubURL string, hubCap int) int {
	capMu.Lock()
	f := deviceCap
	caps := make(map[string]int, len(hubCaps))
	active := make([]string, 0, len(activeHubs))
	for h := range activeHubs {
		active = append(active, h)
		caps[h] = hubCaps[h]
	}
	capMu.Unlock()
	if f == nil {
		return hubCap
	}
	dc := f()
	if dc <= 0 {
		return hubCap
	}
	if _, ok := caps[hubURL]; !ok {
		active = append(active, hubURL)
	}
	caps[hubURL] = hubCap
	share := usage.SplitCap(dc, caps, active)[hubURL]
	if share <= 0 {
		share = 1 // a device cap never means "nothing at all"
	}
	return share
}
