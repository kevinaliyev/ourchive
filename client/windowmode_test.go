package main

import (
	"testing"

	"github.com/ourchive/ourchive/internal/clientcore"
)

func TestTitleForNamesTheHubInUse(t *testing.T) {
	hub := func(id, name, url, reported string) clientcore.HubView {
		v := clientcore.HubView{Hub: clientcore.Hub{ID: id, Name: name, URL: url}}
		if reported != "" {
			v.Info = &clientcore.HubInfo{Name: reported}
		}
		return v
	}
	hubs := []clientcore.HubView{
		hub("a", "Family archive", "https://archive.example.com", "The Archive"),
		hub("b", "", "https://files.example.org", "Club files"),
		hub("c", "  ", "http://localhost:8080", ""),
	}
	for _, tc := range []struct {
		active, want string
	}{
		{"a", "ourchive - Family archive"}, // the label it was saved with
		{"b", "ourchive - Club files"},     // else the hub's own name
		{"c", "ourchive - localhost:8080"}, // else its address
		{"", "ourchive"},                   // no hub in use
		{"gone", "ourchive"},               // an active ID that's no longer saved
	} {
		if got := titleFor(clientcore.State{Hubs: hubs, ActiveHubID: tc.active}); got != tc.want {
			t.Errorf("active %q: title %q, want %q", tc.active, got, tc.want)
		}
	}
}
