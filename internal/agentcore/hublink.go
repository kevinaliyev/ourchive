package agentcore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ourchive/ourchive/internal/hosthealth"
	"github.com/ourchive/ourchive/internal/vfs"
	"github.com/ourchive/ourchive/pkg/protocol"
)

// hubLink is a live hub connection's host-health side (design §11, phase 6): requests to the hub
// over the control stream (references, owner actions) and the 6-hour file pass.
type hubLink struct {
	hub string
	// control is the hub's agent_control level; 0 means an older hub.
	control int
	send    func(protocol.ControlEnvelope) error
	// snapshot returns the config path and the mounts as last validated.
	snapshot func() (cfgPath string, mounts []protocol.FolderMount, readOnly bool)

	mu      sync.Mutex
	waiting map[string]chan protocol.ControlEnvelope
	done    chan struct{}

	checkNow chan struct{}
	poke     chan struct{}
	busy     atomic.Bool
	next     atomic.Pointer[time.Time]
}

// links holds the live hubLink for each connected hub.
var links sync.Map

// Timings, variables so tests can shorten them.
var (
	// filePassDelay is how long after connecting a due file pass starts, so the hub's config push
	// lands first.
	filePassDelay = 30 * time.Second
	// filePassRetry is the wait after a pass the hub couldn't answer.
	filePassRetry = 10 * time.Minute
	// hubRequestTimeout bounds one request over the control stream.
	hubRequestTimeout = 15 * time.Second
)

// errHubTooOld is an action that needs the hub, against a hub without agent_control.
var errHubTooOld = errors.New("this hub doesn't accept changes from the app's Host health page yet; update the hub, or make the change in Contribution")

// errNotConnected is an action that needs the hub while its connection is down.
var errNotConnected = errors.New("this computer isn't connected to that hub right now; try again once it is")

func newHubLink(hub string, control int, send func(protocol.ControlEnvelope) error) *hubLink {
	return &hubLink{
		hub:      hub,
		control:  control,
		send:     send,
		waiting:  map[string]chan protocol.ControlEnvelope{},
		done:     make(chan struct{}),
		checkNow: make(chan struct{}, 1),
		poke:     make(chan struct{}, 1),
	}
}

func liveLink(hub string) *hubLink {
	if v, ok := links.Load(hub); ok {
		return v.(*hubLink)
	}
	return nil
}

// close fails every request still waiting.
func (l *hubLink) close() { close(l.done) }

// deliver hands the hub's answer to the request waiting for it.
func (l *hubLink) deliver(env protocol.ControlEnvelope) {
	l.mu.Lock()
	ch := l.waiting[env.ID]
	l.mu.Unlock()
	if ch != nil {
		select {
		case ch <- env:
		default:
		}
	}
}

// request sends env with a new ID and waits for the hub's answer.
func (l *hubLink) request(ctx context.Context, env protocol.ControlEnvelope) (protocol.ControlEnvelope, error) {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	env.ID = hex.EncodeToString(b)
	ch := make(chan protocol.ControlEnvelope, 1)
	l.mu.Lock()
	l.waiting[env.ID] = ch
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		delete(l.waiting, env.ID)
		l.mu.Unlock()
	}()
	if err := l.send(env); err != nil {
		return protocol.ControlEnvelope{}, errNotConnected
	}
	timer := time.NewTimer(hubRequestTimeout)
	defer timer.Stop()
	select {
	case r := <-ch:
		return r, nil
	case <-l.done:
		return protocol.ControlEnvelope{}, errNotConnected
	case <-ctx.Done():
		return protocol.ControlEnvelope{}, ctx.Err()
	case <-timer.C:
		return protocol.ControlEnvelope{}, errors.New("the hub didn't answer in time")
	}
}

// mountAction asks the hub to apply an owner action.
func (l *hubLink) mountAction(ctx context.Context, a protocol.MountAction) error {
	if l.control < 1 {
		return errHubTooOld
	}
	r, err := l.request(ctx, protocol.ControlEnvelope{Type: protocol.ControlMountAction, Action: &a})
	if err != nil {
		return err
	}
	if r.Error != "" {
		return errors.New(r.Error)
	}
	return nil
}

// recheck asks for a heartbeat now, so an action shows on the hub and the page at once.
func (l *hubLink) recheck() {
	select {
	case l.poke <- struct{}{}:
	default:
	}
}

// checkFilesNow starts a file pass now (the page's "Check files now").
func (l *hubLink) checkFilesNow() {
	select {
	case l.checkNow <- struct{}{}:
	default:
	}
}

// runFilePasses runs the file pass on the 6-hour rule until ctx ends: once the connection is up
// if the last pass is older than the interval, otherwise when it falls due; then every interval.
func (l *hubLink) runFilePasses(ctx context.Context) {
	due := time.Now().Add(filePassDelay)
	if last := healthTracker().LastFileCheck(l.hub); !last.IsZero() {
		if d := last.Add(hosthealth.FileCheckInterval); d.After(due) {
			due = d
		}
	}
	for {
		next := due
		l.next.Store(&next)
		timer := time.NewTimer(time.Until(due))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		case <-l.checkNow:
			timer.Stop()
		}
		l.busy.Store(true)
		err := l.filePass(ctx)
		l.busy.Store(false)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			log.Printf("host health: file check for %s: %v (trying again in %s)", l.hub, err, filePassRetry)
			due = time.Now().Add(filePassRetry)
			continue
		}
		due = time.Now().Add(hosthealth.FileCheckInterval)
	}
}

// fileHealthChunk bounds one file_health message (the hub reads lines of up to 1 MiB).
const fileHealthChunk = 1000

// filePass checks every file the hub references on a share this machine serves, and every
// single-file share, then records the results and reports them to the hub. It only reads.
func (l *hubLink) filePass(ctx context.Context) error {
	_, mounts, _ := l.snapshot()
	tr := healthTracker()

	var refs []protocol.FileRef
	if l.control >= 1 {
		r, err := l.request(ctx, protocol.ControlEnvelope{Type: protocol.ControlRefsRequest})
		if err != nil {
			return err
		}
		if r.Error != "" {
			return errors.New(r.Error)
		}
		refs = r.Refs
	}

	served := map[string]protocol.FolderMount{}
	for _, m := range mounts {
		if m.Enabled && !m.NeedsApproval {
			served[m.ID] = m
		}
	}

	var obs []hosthealth.FileObservation
	for i, ref := range refs {
		if i >= protocol.MaxFileRefs || ctx.Err() != nil {
			break
		}
		m, ok := served[ref.MountID]
		if !ok || m.Kind == "file" {
			continue // not served here; a single-file share is checked as itself below
		}
		root, err := vfs.ExpandLocalPath(m.LocalPath)
		if err != nil {
			continue
		}
		key := ref.Kind + ":" + ref.ID
		expect := tr.FileBaseline(l.hub, key, ref.FastHash, ref.SizeBytes)
		o := hosthealth.FileObservation{Ref: key, MountID: m.ID, Path: ref.Path, IsDir: ref.IsDir, Label: ref.Label, Expect: expect}
		share, _ := tr.Share(l.hub, m.ID)
		switch share.Status {
		case hosthealth.StatusUnavailable, hosthealth.StatusMissing:
			o.Result = hosthealth.FileResult{Status: share.Status, Detail: "its share is " + string(share.Status)}
		case hosthealth.StatusReplaced:
			continue // a different folder is there; its files say nothing about these
		default:
			o.Result = healthChecker.CheckFile(hosthealth.FileRef{Root: root, RelPath: ref.Path, IsDir: ref.IsDir, Within: root, Expect: expect})
			if o.Result.Status == hosthealth.StatusMoved {
				if rel, inside := hosthealth.RelInside(root, o.Result.NewPath); inside {
					o.NewRel = rel
					o.Result.Detail = "moved to " + rel
				} else {
					o.Result = hosthealth.FileResult{Status: hosthealth.StatusMissing, Detail: "it's no longer there"}
				}
			}
		}
		obs = append(obs, o)
	}

	shareFiles := map[string]hosthealth.FileResult{}
	for _, m := range served {
		if m.Kind != "file" || ctx.Err() != nil {
			continue
		}
		path, err := vfs.ExpandLocalPath(m.LocalPath)
		if err != nil {
			continue
		}
		share, _ := tr.Share(l.hub, m.ID)
		if share.Status == hosthealth.StatusUnavailable || share.Status == hosthealth.StatusReplaced {
			continue
		}
		shareFiles[m.ID] = healthChecker.CheckFile(hosthealth.FileRef{
			Root: filepath.Dir(path), RelPath: filepath.Base(path), Expect: tr.ShareFileBaseline(l.hub, m.ID),
		})
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	sum := tr.ObserveFiles(l.hub, obs, shareFiles)
	log.Printf("host health: file check for %s: %s", l.hub, sum)
	l.recheck()
	if l.control >= 1 {
		return l.reportFiles(obs)
	}
	return nil
}

// reportFiles sends a pass's results to the hub, in chunks.
func (l *hubLink) reportFiles(obs []hosthealth.FileObservation) error {
	var files []protocol.FileHealth
	for _, o := range obs {
		files = append(files, fileHealthFor(o))
	}
	for len(files) > 0 {
		n := min(len(files), fileHealthChunk)
		if err := l.send(protocol.ControlEnvelope{Type: protocol.ControlFileHealth, Files: files[:n]}); err != nil {
			return fmt.Errorf("reporting to the hub: %w", err)
		}
		files = files[n:]
	}
	return nil
}

func fileHealthFor(o hosthealth.FileObservation) protocol.FileHealth {
	kind, id := splitRef(o.Ref)
	fh := protocol.FileHealth{Kind: kind, ID: id, MountID: o.MountID, Status: string(o.Result.Status), NewPath: o.NewRel}
	if o.Result.Status == hosthealth.StatusOK && !o.IsDir {
		fh.FastHash, fh.SizeBytes = o.Result.Current.FastHash, o.Result.Current.Size
	}
	return fh
}

// splitRef splits "share:<slug>" into its kind and ID.
func splitRef(ref string) (string, string) {
	for i := 0; i < len(ref); i++ {
		if ref[i] == ':' {
			return ref[:i], ref[i+1:]
		}
	}
	return "", ref
}
