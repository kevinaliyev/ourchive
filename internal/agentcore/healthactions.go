package agentcore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/ourchive/ourchive/internal/hosthealth"
	"github.com/ourchive/ourchive/internal/vfs"
	"github.com/ourchive/ourchive/pkg/protocol"
)

// HostHealth is the app's Host health page (design §11): this device's shares and the files hubs
// reference, on every hub this engine serves, with the actions each allows now, and the event log.
func (r *Runner) HostHealth() hosthealth.Report {
	tr := healthTracker()
	grace := missingGrace()
	now := time.Now().UTC()
	rep := hosthealth.Report{
		Hubs:             []hosthealth.HubReport{},
		GraceSeconds:     int64(grace / time.Second),
		FileCheckSeconds: int64(hosthealth.FileCheckInterval / time.Second),
		MovedLookup:      hosthealth.MovedLookupSupported,
		Events:           tr.Events(200),
	}
	if l := tr.Log(); l != nil {
		rep.LogPath = l.Path()
	}
	if rep.Events == nil {
		rep.Events = []hosthealth.Event{}
	}
	for _, hub := range r.Hubs() {
		w := r.worker(hub)
		if w == nil {
			continue
		}
		w.cfgMu.RLock()
		hr := hosthealth.HubReport{HubURL: hub, NodeName: w.cfg.DisplayName, ReadOnly: w.cfg.ReadOnly}
		w.cfgMu.RUnlock()
		ab := hosthealth.HubAbilities{ReadOnly: hr.ReadOnly}
		if l := liveLink(hub); l != nil {
			hr.Connected, hr.HubActions = true, l.control >= 1
			ab.Connected, ab.HubActions = true, l.control >= 1
			hr.FileCheckBusy = l.busy.Load()
			if n := l.next.Load(); n != nil && !hr.FileCheckBusy {
				t := n.UTC()
				hr.NextFileCheck = &t
			}
		}
		shares, files, last, checked := tr.Hub(hub)
		if !last.IsZero() {
			hr.LastFileCheck = &last
		}
		hr.FilesChecked = checked
		names := map[string]string{}
		hr.Shares = []hosthealth.ShareView{}
		for _, s := range shares {
			names[s.ID] = s.Name
			v := hosthealth.ShareView{
				ID: s.ID, Name: s.Name, Kind: s.Kind, Path: s.Path, Status: s.Status, Detail: s.Detail, Since: s.Since,
				Ignored:    s.Ignored != "" && s.Ignored == s.Status,
				RemoveFrom: hosthealth.RemoveFrom(s, grace),
				Actions:    hosthealth.ShareActions(s, now, grace, ab),
			}
			if s.File != nil && s.Status == hosthealth.StatusMoved {
				v.NewPath = s.File.NewPath
			}
			hr.Shares = append(hr.Shares, v)
		}
		hr.Files = []hosthealth.FileView{}
		for _, f := range files {
			if f.Status == hosthealth.StatusOK {
				continue
			}
			hr.Files = append(hr.Files, hosthealth.FileView{
				Ref: f.Ref, MountID: f.MountID, ShareName: names[f.MountID], Path: f.Path, IsDir: f.IsDir, Label: f.Label,
				Status: f.Status, Detail: f.Detail, Since: f.Since, NewPath: f.NewPath,
				Ignored: f.Ignored != "" && f.Ignored == f.Status,
				Actions: hosthealth.FileActions(f, ab),
			})
		}
		rep.Hubs = append(rep.Hubs, hr)
	}
	return rep
}

func (r *Runner) worker(hub string) *worker {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.workers[NormalizeHubURL(hub)]
}

// HostHealthAction carries out one click on the Host health page and returns what to tell the
// user. Nothing here deletes, moves or renames anything on disk: removing, relinking and
// repointing change the hub's records, and accepting a folder rewrites only its marker.
func (r *Runner) HostHealthAction(ctx context.Context, req hosthealth.ActionRequest) (string, error) {
	w := r.worker(req.HubURL)
	if w == nil {
		return "", errors.New("this computer doesn't share with that hub")
	}
	hub := w.hubURL
	tr := healthTracker()
	tg := hosthealth.Target{Hub: hub, MountID: req.MountID, Ref: req.Ref}
	link := liveLink(hub)

	switch req.Action {
	case hosthealth.ActionCheckFiles:
		if link == nil {
			return "", errNotConnected
		}
		link.checkFilesNow()
		return "Checking the files now.", nil
	case hosthealth.ActionIgnore, hosthealth.ActionUnignore:
		if err := tr.SetIgnored(tg, req.Action == hosthealth.ActionIgnore); err != nil {
			return "", err
		}
		return "", nil
	}

	if req.Ref != "" {
		if req.Action != hosthealth.ActionAccept {
			return "", fmt.Errorf("%q isn't an action for a file", req.Action)
		}
		return r.acceptFile(ctx, w, link, tg)
	}

	w.cfgMu.RLock()
	var mount protocol.FolderMount
	found := false
	for _, m := range w.cfg.Mounts {
		if m.ID == req.MountID {
			mount, found = m, true
		}
	}
	readOnly := w.cfg.ReadOnly
	w.cfgMu.RUnlock()
	share, recorded := tr.Share(hub, req.MountID)
	if !found || !recorded {
		return "", hosthealth.ErrUnknownTarget
	}

	switch req.Action {
	case hosthealth.ActionRemove:
		if !hosthealth.ProposeRemoval(share.Status, share.Since, time.Now(), missingGrace()) {
			return "", errors.New("removal is only offered for a share that has been missing or unavailable for longer than hosts.missing_grace")
		}
		if link == nil {
			return "", errNotConnected
		}
		if err := link.mountAction(ctx, protocol.MountAction{Action: protocol.MountRemove, MountID: mount.ID}); err != nil {
			return "", err
		}
		tr.ForgetShare(hub, mount.ID, fmt.Sprintf("removed the share from the hub after it was %s since %s; nothing on the disk was touched",
			share.Status, share.Since.Local().Format("2 Jan 2006 15:04")))
		return "The share was removed from the hub. Nothing on this computer was deleted.", nil

	case hosthealth.ActionRelink:
		if link == nil {
			return "", errNotConnected
		}
		return r.relink(ctx, w, link, mount, req.Path)

	case hosthealth.ActionAccept:
		switch share.Accept {
		case "marker":
			if readOnly || mount.Kind == "file" {
				return "", errors.New("this computer is read-only here, so it doesn't mark folders")
			}
			path, err := vfs.ExpandLocalPath(mount.LocalPath)
			if err != nil {
				return "", err
			}
			if info, err := os.Stat(path); err != nil || !info.IsDir() {
				return "", errors.New("the folder isn't there to mark")
			}
			vol, _ := hosthealth.OSProbe{}.Volume(path)
			if err := hosthealth.WriteMarker(path, hosthealth.Marker{MountID: mount.ID, CreatedAt: time.Now().UTC(), VolumeID: vol}); err != nil {
				return "", fmt.Errorf("could not mark the folder: %w", err)
			}
			tr.LogAction(tg, share.Name, "accepted this folder as the share ("+path+"): its marker was rewritten")
			if link != nil {
				link.recheck()
			}
			return "This folder is now marked as the share.", nil
		case "hash":
			if _, err := tr.AcceptChange(tg); err != nil {
				return "", err
			}
			if link != nil {
				link.recheck()
			}
			return "The file's new contents are now what it's checked against.", nil
		case "relink":
			if share.File == nil || share.File.NewPath == "" {
				return "", errors.New("there is no new place to follow")
			}
			if link == nil {
				return "", errNotConnected
			}
			return r.relink(ctx, w, link, mount, share.File.NewPath)
		}
		return "", errors.New("there is nothing to accept for this share")
	}
	return "", fmt.Errorf("unknown action %q", req.Action)
}

// relink points a share at another folder or file on this computer: it must exist and be the
// same kind, and a folder another share has marked is refused. The person chose it in the app on
// this computer, so it's approved for this hub before the hub is told.
func (r *Runner) relink(ctx context.Context, w *worker, link *hubLink, mount protocol.FolderMount, raw string) (string, error) {
	if link.control < 1 {
		return "", errHubTooOld // before approving anything
	}
	path, err := normalizeLocalPath(raw)
	if err != nil || strings.TrimSpace(raw) == "" {
		return "", errors.New("give the folder's full path on this computer")
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("%s isn't there", path)
	}
	isFile := mount.Kind == "file"
	if info.IsDir() == isFile {
		if isFile {
			return "", errors.New("this share is a single file, so pick a file")
		}
		return "", errors.New("this share is a folder, so pick a folder")
	}
	if !isFile {
		if mk, err := hosthealth.ReadMarker(path); err == nil && mk.MountID != mount.ID {
			return "", errors.New("that folder is marked as a different share, so it can't take this one's place")
		}
	}
	if err := ApproveFolder(w.path, path); err != nil {
		return "", fmt.Errorf("could not approve %s: %w", path, err)
	}
	if err := link.mountAction(ctx, protocol.MountAction{Action: protocol.MountRelink, MountID: mount.ID, LocalPath: path}); err != nil {
		return "", err
	}
	healthTracker().LogAction(hosthealth.Target{Hub: w.hubURL, MountID: mount.ID}, mount.Name, "relinked from "+mount.LocalPath+" to "+path)
	return "Relinked. The share is checked at its new path within a few seconds.", nil
}

// acceptFile accepts a referenced file's change (new contents) or its move (the hub's link or
// tag follows it).
func (r *Runner) acceptFile(ctx context.Context, w *worker, link *hubLink, tg hosthealth.Target) (string, error) {
	tr := healthTracker()
	f, ok := tr.File(tg.Hub, tg.Ref)
	if !ok {
		return "", hosthealth.ErrUnknownTarget
	}
	kind, id := splitRef(f.Ref)
	switch f.Status {
	case hosthealth.StatusChanged:
		b, err := tr.AcceptChange(tg)
		if err != nil {
			return "", err
		}
		if link != nil && link.control >= 1 {
			_ = link.send(protocol.ControlEnvelope{Type: protocol.ControlFileHealth, Files: []protocol.FileHealth{{
				Kind: kind, ID: id, MountID: f.MountID, Status: string(hosthealth.StatusOK), FastHash: b.FastHash, SizeBytes: b.Size,
			}}})
		}
		return "The file's new contents are now what it's checked against.", nil
	case hosthealth.StatusMoved:
		if f.NewPath == "" {
			return "", errors.New("there is no new place to follow")
		}
		if link == nil {
			return "", errNotConnected
		}
		if err := link.mountAction(ctx, protocol.MountAction{Action: protocol.MountRepoint, MountID: f.MountID, RefKind: kind, RefID: id, NewPath: f.NewPath}); err != nil {
			return "", err
		}
		tr.Repointed(tg, f.NewPath)
		return "The hub now points at the file's new place.", nil
	}
	return "", errors.New("there is nothing to accept for this file")
}

// HostHealthReport is HostHealth for the app window's bridge (clientcore.HostHealthSource).
func (r *Runner) HostHealthReport(context.Context) (hosthealth.Report, error) {
	return r.HostHealth(), nil
}
