//go:build !ios && !android

package main

import (
	"context"
	"errors"
	"log"
	"path/filepath"
	"sync"

	"github.com/ourchive/ourchive/internal/agentcore"
	"github.com/ourchive/ourchive/internal/clientcore"
	"github.com/ourchive/ourchive/internal/hostservice"
	"github.com/ourchive/ourchive/internal/ipc"
)

const isMobile = false

// contributor owns the embedded agent on desktop platforms.
type contributor struct {
	agent    clientcore.Agent
	enroll   clientcore.EnrollFunc
	linkHost clientcore.LinkHostFunc
	// approveFolder approves a folder for sharing with a hub on this computer.
	approveFolder func(hubURL, path string) error
	note          string

	runner   *agentcore.Runner
	lock     *agentcore.InstanceLock
	cancel   context.CancelFunc
	done     chan struct{}
	stopOnce sync.Once
}

// startContributor takes the per-user agent lock and loads enrolled hubs. If the headless CLI
// agent already runs on this machine, the app still works as a client but leaves contributing to
// that process, and says so in the UI.
func startContributor() *contributor {
	lock, err := agentcore.AcquireInstanceLock("Ourchive desktop app")
	if err != nil {
		note := "Contributing is unavailable: " + err.Error()
		if errors.Is(err, agentcore.ErrAlreadyRunning) {
			note = "This computer is already contributing through the ourchive-agent service. " +
				"Run `ourchive-agent service uninstall`, stop it, and restart the app to manage contributing here."
		}
		log.Print(note)
		return &contributor{note: note}
	}
	agentcore.EnableUsageFile(filepath.Join(agentcore.ConfigDir(), "usage.json"))
	runner := agentcore.New(agentcore.Options{MaxRetries: 5})
	return &contributor{
		agent:  runner,
		runner: runner,
		lock:   lock,
		enroll: func(ctx context.Context, req clientcore.EnrollRequest) (string, error) {
			res, err := agentcore.Enroll(ctx, agentcore.EnrollOptions{
				HubURL:   req.HubURL,
				Token:    req.Token,
				Name:     req.Name,
				ReadOnly: req.ReadOnly,
			})
			if err != nil {
				return "", err
			}
			return res.ConfigPath, nil
		},
		// Moves this computer's connections onto key sign-in once the identity is unlocked.
		linkHost: func(ctx context.Context, hubURL string, certify clientcore.CertifyHostFunc) (bool, error) {
			return agentcore.LinkHost(ctx, agentcore.LinkOptions{
				ConfigPath: agentcore.DefaultHubConfigPath(hubURL),
				Certify:    agentcore.CertifyFunc(certify),
			})
		},
		approveFolder: func(hubURL, path string) error {
			return agentcore.ApproveFolder(agentcore.DefaultHubConfigPath(hubURL), path)
		},
	}
}

// run starts the agent in the background.
func (c *contributor) run(ctx context.Context) {
	if c.runner == nil {
		return
	}
	ctx, c.cancel = context.WithCancel(ctx)
	c.done = make(chan struct{})
	go func() {
		defer close(c.done)
		_ = c.runner.Run(ctx)
	}()

	// Serve the local service socket while this app holds the agent lock, so
	// `ourchive-agent status` works whichever of the two is contributing.
	if l, err := ipc.Listen(ipc.DefaultSocketPath()); err != nil {
		log.Printf("local service socket unavailable: %v", err)
	} else {
		srv := ipc.NewServer("ourchive-app", version)
		hostservice.Register(srv, c.runner)
		go func() {
			if err := srv.Serve(ctx, l); err != nil {
				log.Printf("local service socket stopped: %v", err)
			}
		}()
	}
}

// stop disconnects every hub and releases the agent lock.
func (c *contributor) stop() {
	c.stopOnce.Do(func() {
		if c.cancel != nil {
			c.cancel()
			<-c.done
		}
		c.lock.Release()
	})
}

// retryAll is used by the tray.
func (c *contributor) retryAll() {
	if c.runner != nil {
		c.runner.RetryAll()
	}
}
