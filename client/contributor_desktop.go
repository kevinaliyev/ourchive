//go:build !ios && !android

package main

import (
	"context"
	"errors"
	"log"
	"path/filepath"
	"sync"
	"time"

	"github.com/ourchive/ourchive/internal/agentcore"
	"github.com/ourchive/ourchive/internal/clientcore"
	"github.com/ourchive/ourchive/internal/devicekeys"
	"github.com/ourchive/ourchive/internal/hostservice"
	"github.com/ourchive/ourchive/internal/hubsession"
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
	// sessions is the app's own service's hub sessions and proxy. Nil keeps them in the window.
	sessions hubsession.Sessions
	// device is the app's own service's device keys, given with sessions. Nil keeps them in the
	// window, which then keeps hubs signed in only while it runs.
	device devicekeys.Keys
	// serviceTray is set when the app's own service shows the tray, so the window doesn't.
	serviceTray bool

	// remote is set when the background service runs sharing (design §10): the usual case.
	remote *remoteAgent
	// stuck is set when the app's own service holds sharing but doesn't answer the window, or
	// ourchive-agent does (its problem is then cliHeldProblem).
	stuck *stuckService
	// cli offers to take over from the command-line agent where it starts at login or shares.
	cli      *cliTakeover
	runner   *agentcore.Runner
	lock     *agentcore.InstanceLock
	cancel   context.CancelFunc
	done     chan struct{}
	stopOnce sync.Once
}

// startContributor connects to the background service that runs sharing, starting it if needed,
// so closing or crashing the window doesn't stop hosting. `ourchive-agent run`, when it holds the
// agent lock, answers on the same socket and is used the same way. Only if no service can be
// reached does the window run the engine itself, as before. Then it looks for a command-line
// agent the app could take over from.
func startContributor() *contributor {
	c := connectContributor()
	var held *stuckService
	if c.stuck != nil && c.stuck.problem == cliHeldProblem {
		held = c.stuck
	}
	c.cli = newCLITakeover(realCLIDeps(), held, c.remote != nil && !c.remote.ownService(), c.retryAll)
	return c
}

func connectContributor() *contributor {
	c := localContributorFuncs()
	socket := ipc.DefaultSocketPath()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if client, hello, err := connectService(ctx, socket); err == nil {
		log.Printf("sharing runs in the background service (%s %s)", hello.Service, hello.Version)
		c.remote = newRemoteAgent(client, hello, socket)
		c.agent = c.remote
		c.sessions, c.device = serviceSessions(ctx, c.remote)
		if c.remote.ownService() {
			if shown, err := serviceTrayShown(ctx, client); err == nil {
				c.serviceTray = shown
			}
		}
		c.remote.start()
		return c
	} else {
		log.Printf("background service unavailable (%v); sharing runs in this window", err)
	}
	return startInProcess(c)
}

// serviceSessions returns the app's own service's hub sessions and device keys, so the proxy,
// the sessions and key sign-in live there too. `ourchive-agent run` has none, and then the window
// keeps its own (nil, nil).
func serviceSessions(ctx context.Context, remote *remoteAgent) (hubsession.Sessions, devicekeys.Keys) {
	if !remote.ownService() {
		return nil, nil
	}
	sessions := hubsession.NewRemote(remote)
	if err := sessions.Refresh(ctx); err != nil {
		log.Printf("hub sessions stay in this window: the background service didn't list them (%v)", err)
		return nil, nil
	}
	device := devicekeys.NewRemote(remote)
	if err := device.Refresh(ctx); err != nil {
		log.Printf("hub sessions stay in this window: the background service didn't list its device keys (%v)", err)
		return nil, nil
	}
	reload := func(ctx context.Context) {
		if err := sessions.Refresh(ctx); err != nil {
			log.Printf("reloading hub sessions from the background service: %v", err)
		}
		if err := device.Refresh(ctx); err != nil {
			log.Printf("reloading device keys from the background service: %v", err)
		}
		sessions.Notify()
	}
	remote.onConnect = reload
	// The service signed in or out by itself (key sign-in, renewals): show it.
	remote.onKeys = reload
	log.Print("hub sessions, key sign-in and the proxy run in the background service")
	return sessions, device
}

// localContributorFuncs are the window-side pieces that work the same either way: they write
// files the engine reads (a new hub config, approvals, the linked marker).
func localContributorFuncs() *contributor {
	return &contributor{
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

// startInProcess is the fallback: this window takes the agent lock and runs the engine.
func startInProcess(base *contributor) *contributor {
	lock, err := agentcore.AcquireInstanceLock("Ourchive desktop app")
	if err != nil {
		note := "Contributing is unavailable: " + err.Error()
		if errors.Is(err, agentcore.ErrAlreadyRunning) {
			if owner, pid := agentcore.LockHolder(); owner == serviceLockOwner {
				// The app's own service took the lock but its socket doesn't answer this window.
				log.Printf("the background service (pid %d) holds this computer's sharing but doesn't answer this window", pid)
				return stuckContributor(base, ipc.DefaultSocketPath(), stuckProblem)
			} else if owner == cliAgentOwner {
				// `ourchive-agent run` from before the service socket: the app offers to take
				// over (cliTakeover), then shares through its own service.
				log.Printf("ourchive-agent (pid %d) holds this computer's sharing and doesn't answer this window", pid)
				return stuckContributor(base, ipc.DefaultSocketPath(), cliHeldProblem)
			}
		}
		log.Print(note)
		return &contributor{note: note}
	}
	agentcore.EnableUsageFile(filepath.Join(agentcore.ConfigDir(), "usage.json"))
	enableHostHealth(context.Background())
	runner := agentcore.New(agentcore.Options{MaxRetries: 5})
	base.agent, base.runner, base.lock = runner, runner, lock
	return base
}

// run starts the agent in the background.
func (c *contributor) run(ctx context.Context) {
	if c.remote != nil || c.runner == nil {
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
		hostservice.Register(srv, c.runner, hostservice.Options{HubsDir: agentcore.HubsDir()})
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
		if c.stuck != nil {
			c.stuck.stop()
			return
		}
		if c.remote != nil {
			// Quitting the app stops sharing too; a crash skips this and the service carries on.
			c.remote.close(true)
			return
		}
		if c.cancel != nil {
			c.cancel()
			<-c.done
		}
		c.lock.Release()
	})
}

// onServiceQuit sets what runs when the app's own service quits on purpose (Quit in its tray).
func (c *contributor) onServiceQuit(fn func()) {
	if c.remote != nil {
		c.remote.setOnQuit(fn)
	}
}

// retryAll is used by the tray.
func (c *contributor) retryAll() {
	if c.stuck != nil {
		c.stuck.RetryAll()
		return
	}
	if c.remote != nil {
		c.remote.RetryAll()
		return
	}
	if c.runner != nil {
		c.runner.RetryAll()
	}
}
