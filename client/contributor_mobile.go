//go:build ios || android

package main

import (
	"context"

	"github.com/ourchive/ourchive/internal/clientcore"
	"github.com/ourchive/ourchive/internal/hubsession"
)

const isMobile = true

// Mobile operating systems suspend background apps, so a phone cannot keep a contributor tunnel
// open. Mobile builds are members-only clients: browse, upload, download and share.
type contributor struct {
	agent         clientcore.Agent
	enroll        clientcore.EnrollFunc
	linkHost      clientcore.LinkHostFunc
	approveFolder func(hubURL, path string) error
	note          string
	// sessions is always nil on phones: the window keeps its own hub sessions.
	sessions hubsession.Sessions
}

func startContributor() *contributor {
	return &contributor{note: "Phones and tablets can browse and share, but cannot contribute storage."}
}

func (c *contributor) run(context.Context) {}
func (c *contributor) stop()               {}
func (c *contributor) retryAll()           {}

// runServiceMode: phones and tablets don't contribute storage, so there is no background service.
func runServiceMode() int { return 1 }
