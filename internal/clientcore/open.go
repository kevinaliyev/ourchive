package clientcore

import (
	"strings"
	"time"

	"github.com/ourchive/ourchive/internal/hubaddr"
)

// suggestionTTL is how long a hub address from the website's "Open Ourchive app" button waits
// in Add hub.
const suggestionTTL = 10 * time.Minute

type hubSuggestion struct {
	URL        string
	ReceivedAt time.Time
}

// SuggestedHubView is a hub address from ourchive://open?hub=…, shown pre-filled in Add hub.
type SuggestedHubView struct {
	URL        string    `json:"url"`
	ReceivedAt time.Time `json:"received_at"`
}

// openHub handles the hub parameter of ourchive://open, the website's "Open Ourchive app"
// button. A saved hub becomes the active one. Any other address is only suggested: the UI
// pre-fills Add hub with it, and nothing is added until the user confirms there. It never signs
// in. An address that doesn't parse is ignored.
func (c *Core) openHub(raw string) {
	if strings.TrimSpace(raw) == "" {
		return
	}
	norm, err := hubaddr.Normalize(raw)
	if err != nil {
		return
	}
	if hub, ok := c.hubs.FindByURL(norm); ok {
		if err := c.hubs.SetActive(hub.ID); err == nil {
			c.probeHubAsync(hub)
		}
		c.clearSuggestion("")
		c.changed()
		return
	}
	c.mu.Lock()
	c.suggestion = &hubSuggestion{URL: norm, ReceivedAt: time.Now()}
	c.mu.Unlock()
	c.changed()
}

// clearSuggestion drops the suggested hub; with url set, only when it is that address.
func (c *Core) clearSuggestion(url string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.suggestion == nil || (url != "" && c.suggestion.URL != url) {
		return false
	}
	c.suggestion = nil
	return true
}

// suggestionViewLocked returns the live suggestion for State; c.mu must be held.
func (c *Core) suggestionViewLocked(now time.Time) *SuggestedHubView {
	s := c.suggestion
	if s == nil || now.Sub(s.ReceivedAt) > suggestionTTL {
		return nil
	}
	if _, saved := c.hubs.FindByURL(s.URL); saved {
		return nil
	}
	return &SuggestedHubView{URL: s.URL, ReceivedAt: s.ReceivedAt}
}
