package hosthealth

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Tracker is this device's host-health record for every hub it serves (design §11): each share's
// status and since (when this device first saw that status), the user's ignore, and each
// referenced file's baseline. It is saved to a JSON file when one is given, so "unavailable since
// Tuesday" survives restarts, and it writes status changes and actions to the event log.
//
// It never touches user data. Removing, relinking and repointing happen on the hub, after a click.
type Tracker struct {
	// Now is the clock; tests set it.
	Now func() time.Time

	mu   sync.Mutex
	path string
	log  *Log
	st   trackerFile
}

type trackerFile struct {
	Hubs map[string]*HubRecord `json:"hubs"`
}

// HubRecord is one hub's part of the record.
type HubRecord struct {
	Shares map[string]*ShareRecord `json:"shares,omitempty"`
	// Files are the hub's references (share links, tagged items), keyed by Ref.
	Files         map[string]*FileRecord `json:"files,omitempty"`
	LastFileCheck time.Time              `json:"last_file_check,omitempty"`
	FilesChecked  int                    `json:"files_checked,omitempty"`
}

// ShareRecord is one share (mount) as this device last checked it.
type ShareRecord struct {
	ID     string    `json:"id"`
	Name   string    `json:"name"`
	Kind   Kind      `json:"kind"`
	Path   string    `json:"path"`
	Status Status    `json:"status"`
	Detail string    `json:"detail,omitempty"`
	Since  time.Time `json:"since"`
	// Accept says what accepting the status would do ("marker"), from the check.
	Accept string `json:"accept,omitempty"`
	// Ignored is the status the user chose to ignore; it's cleared when the status changes.
	Ignored  Status `json:"ignored,omitempty"`
	VolumeID string `json:"volume_id,omitempty"`
	// File is a single-file share's last file pass and baseline.
	File *FileState `json:"file,omitempty"`
}

// FileState is a single-file share's file pass result and baseline.
type FileState struct {
	Status   Status   `json:"status"`
	Detail   string   `json:"detail,omitempty"`
	NewPath  string   `json:"new_path,omitempty"`
	Baseline Baseline `json:"baseline"`
	Current  Baseline `json:"current"`
}

// FileRecord is one file or folder a hub references, as the last file pass found it.
type FileRecord struct {
	Ref     string `json:"ref"`
	MountID string `json:"mount_id"`
	// Path is the forward-slash path inside the share.
	Path   string    `json:"path"`
	IsDir  bool      `json:"is_dir,omitempty"`
	Label  string    `json:"label,omitempty"`
	Status Status    `json:"status"`
	Detail string    `json:"detail,omitempty"`
	Since  time.Time `json:"since"`
	// Ignored is the status the user chose to ignore; it's cleared when the status changes.
	Ignored Status `json:"ignored,omitempty"`
	// NewPath is where a moved file is now, inside the same share (forward slashes).
	NewPath  string   `json:"new_path,omitempty"`
	Baseline Baseline `json:"baseline"`
	Current  Baseline `json:"current"`
}

// NewTracker returns a record kept in memory only (tests, one-off commands).
func NewTracker() *Tracker {
	return &Tracker{Now: time.Now, st: trackerFile{Hubs: map[string]*HubRecord{}}}
}

// OpenTracker loads the record at path (a missing file starts empty) and logs to l, if set.
func OpenTracker(path string, l *Log) (*Tracker, error) {
	t := NewTracker()
	t.path, t.log = path, l
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return t, nil
	}
	if err != nil {
		return t, err
	}
	var st trackerFile
	if err := json.Unmarshal(b, &st); err != nil {
		return t, fmt.Errorf("%s: %w", path, err)
	}
	if st.Hubs == nil {
		st.Hubs = map[string]*HubRecord{}
	}
	t.st = st
	return t, nil
}

// Log is the tracker's event log, or nil.
func (t *Tracker) Log() *Log { return t.log }

func (t *Tracker) now() time.Time { return t.Now().UTC() }

func (t *Tracker) hubLocked(hub string) *HubRecord {
	h := t.st.Hubs[hub]
	if h == nil {
		h = &HubRecord{}
		t.st.Hubs[hub] = h
	}
	if h.Shares == nil {
		h.Shares = map[string]*ShareRecord{}
	}
	if h.Files == nil {
		h.Files = map[string]*FileRecord{}
	}
	return h
}

func (t *Tracker) saveLocked() {
	if t.path == "" {
		return
	}
	b, err := json.MarshalIndent(t.st, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(t.path), 0o700); err != nil {
		log.Printf("host health: %v", err)
		return
	}
	tmp := t.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		log.Printf("host health: saving %s: %v", t.path, err)
		return
	}
	if err := os.Rename(tmp, t.path); err != nil {
		log.Printf("host health: saving %s: %v", t.path, err)
	}
}

func (t *Tracker) appendLocked(e Event) {
	if e.At.IsZero() {
		e.At = t.now()
	}
	if t.log == nil {
		return
	}
	if err := t.log.Append(e); err != nil {
		log.Printf("host health: event log: %v", err)
	}
}

// ShareCheck is one share's heartbeat check.
type ShareCheck struct {
	ID     string
	Name   string
	Kind   Kind
	Path   string
	Result Result
}

// ShareVolume returns the volume ID recorded for a share (from its marker), or "".
func (t *Tracker) ShareVolume(hub, id string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if h := t.st.Hubs[hub]; h != nil {
		if s := h.Shares[id]; s != nil {
			return s.VolumeID
		}
	}
	return ""
}

// ObserveShares records one heartbeat's checks of hub's shares and returns each share's status as
// the hub should be told it: the mount check, or for a single-file share, the file pass's
// "changed" or "moved" when the mount check agrees. Shares no longer in checks are dropped.
func (t *Tracker) ObserveShares(hub string, checks []ShareCheck) map[string]Result {
	t.mu.Lock()
	defer t.mu.Unlock()
	h := t.hubLocked(hub)
	now := t.now()
	dirty := false
	out := make(map[string]Result, len(checks))
	seen := make(map[string]bool, len(checks))
	for _, c := range checks {
		seen[c.ID] = true
		eff := c.Result
		s := h.Shares[c.ID]
		if s == nil {
			s = &ShareRecord{ID: c.ID, Since: now}
			h.Shares[c.ID] = s
			dirty = true
			if eff.Status != StatusOK {
				t.appendLocked(Event{Hub: hub, MountID: c.ID, Name: c.Name, Kind: "status", To: eff.Status, Detail: eff.Detail})
			}
			s.Status = eff.Status
		}
		if s.Path != c.Path || s.Kind != c.Kind {
			// Relinked, or the hub changed it: a single file's old baseline means nothing now.
			s.File = nil
			dirty = true
		}
		if s.Name != c.Name || s.Path != c.Path || s.Kind != c.Kind {
			s.Name, s.Path, s.Kind = c.Name, c.Path, c.Kind
			dirty = true
		}
		if f := s.File; f != nil {
			switch {
			case eff.Status == StatusOK && f.Status == StatusChanged:
				eff.Status, eff.Detail, eff.Accept = StatusChanged, f.Detail, "hash"
			case eff.Status == StatusMissing && f.Status == StatusMoved:
				eff.Status, eff.Detail, eff.Accept = StatusMoved, f.Detail, "relink"
			}
		}
		if eff.VolumeID != "" && eff.VolumeID != s.VolumeID {
			s.VolumeID = eff.VolumeID
			dirty = true
		}
		if s.Status != eff.Status {
			t.appendLocked(Event{Hub: hub, MountID: c.ID, Name: c.Name, Kind: "status", From: s.Status, To: eff.Status, Detail: eff.Detail})
			s.Status, s.Since, s.Ignored = eff.Status, now, ""
			dirty = true
		}
		if s.Detail != eff.Detail || s.Accept != eff.Accept {
			s.Detail, s.Accept = eff.Detail, eff.Accept
			dirty = true
		}
		out[c.ID] = eff
	}
	for id, s := range h.Shares {
		if seen[id] {
			continue
		}
		if s.Status != StatusOK {
			t.appendLocked(Event{Hub: hub, MountID: id, Name: s.Name, Kind: "removed", From: s.Status,
				Detail: "no longer checked here: removed on the hub, turned off, or not approved"})
		}
		delete(h.Shares, id)
		for k, f := range h.Files {
			if f.MountID == id {
				delete(h.Files, k)
			}
		}
		dirty = true
	}
	if dirty {
		t.saveLocked()
	}
	return out
}

// FileBaseline is what to check a reference against: the recorded baseline, or on first sight the
// hub's own record of the file (so a change since the link was made is caught).
func (t *Tracker) FileBaseline(hub, ref, hubHash string, hubSize int64) Baseline {
	t.mu.Lock()
	defer t.mu.Unlock()
	if h := t.st.Hubs[hub]; h != nil {
		if f := h.Files[ref]; f != nil {
			return f.Baseline
		}
	}
	return Baseline{FastHash: hubHash, Size: hubSize}
}

// ShareFileBaseline is a single-file share's baseline (empty on first sight).
func (t *Tracker) ShareFileBaseline(hub, mountID string) Baseline {
	t.mu.Lock()
	defer t.mu.Unlock()
	if h := t.st.Hubs[hub]; h != nil {
		if s := h.Shares[mountID]; s != nil && s.File != nil {
			return s.File.Baseline
		}
	}
	return Baseline{}
}

// FileObservation is one reference's result in a file pass.
type FileObservation struct {
	Ref     string
	MountID string
	Path    string
	IsDir   bool
	Label   string
	// Expect is the baseline the file was checked against (FileBaseline).
	Expect Baseline
	Result FileResult
	// NewRel is a moved file's new path inside the share (forward slashes).
	NewRel string
}

// PassSummary counts a file pass's results by status.
type PassSummary map[Status]int

func (p PassSummary) String() string {
	total := 0
	for _, n := range p {
		total += n
	}
	parts := []string{fmt.Sprintf("checked %d", total)}
	for _, s := range []Status{StatusOK, StatusMissing, StatusChanged, StatusMoved, StatusReplaced, StatusUnavailable} {
		if p[s] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", p[s], s))
		}
	}
	return strings.Join(parts, ", ")
}

// ObserveFiles records a file pass for hub: references (obs, complete for the hub) and
// single-file shares (shareFiles, by mount ID). References the hub no longer lists are dropped.
// It logs status changes and one "check" event, and returns the counts.
func (t *Tracker) ObserveFiles(hub string, obs []FileObservation, shareFiles map[string]FileResult) PassSummary {
	t.mu.Lock()
	defer t.mu.Unlock()
	h := t.hubLocked(hub)
	now := t.now()
	sum := PassSummary{}
	seen := make(map[string]bool, len(obs))
	for _, o := range obs {
		seen[o.Ref] = true
		sum[o.Result.Status]++
		f := h.Files[o.Ref]
		if f == nil {
			f = &FileRecord{Ref: o.Ref, Since: now, Status: StatusOK, Baseline: o.Expect}
			h.Files[o.Ref] = f
		}
		f.MountID, f.Path, f.IsDir, f.Label = o.MountID, o.Path, o.IsDir, o.Label
		applyFileResult(&f.Baseline, &f.Current, o.Result)
		f.NewPath = ""
		if o.Result.Status == StatusMoved {
			f.NewPath = o.NewRel
		}
		if f.Status != o.Result.Status {
			t.appendLocked(Event{Hub: hub, MountID: o.MountID, Ref: o.Ref, Name: fileName(f), Kind: "status", From: f.Status, To: o.Result.Status, Detail: o.Result.Detail})
			f.Status, f.Since, f.Ignored = o.Result.Status, now, ""
		}
		f.Detail = o.Result.Detail
	}
	for k := range h.Files {
		if !seen[k] {
			delete(h.Files, k)
		}
	}
	for id, res := range shareFiles {
		s := h.Shares[id]
		if s == nil {
			continue
		}
		sum[res.Status]++
		if s.File == nil {
			s.File = &FileState{Status: StatusOK}
		}
		applyFileResult(&s.File.Baseline, &s.File.Current, res)
		s.File.Status, s.File.Detail, s.File.NewPath = res.Status, res.Detail, res.NewPath
	}
	h.LastFileCheck, h.FilesChecked = now, len(obs)+len(shareFiles)
	t.appendLocked(Event{Hub: hub, Kind: "check", Detail: "file check: " + sum.String()})
	t.saveLocked()
	return sum
}

// applyFileResult keeps the baseline until the user accepts a change: an ok result only fills in
// what was missing (the hash on first sight) and re-records the file ID.
func applyFileResult(base, cur *Baseline, r FileResult) {
	*cur = r.Current
	if r.Status != StatusOK {
		return
	}
	if base.FastHash == "" {
		base.FastHash, base.Size = r.Current.FastHash, r.Current.Size
	}
	if r.Current.FileID != "" {
		base.FileID = r.Current.FileID
	}
}

func fileName(f *FileRecord) string {
	if f.Label != "" {
		return f.Label
	}
	return f.Path
}

// Target names a share (MountID) or one of its references (Ref).
type Target struct {
	Hub     string
	MountID string
	Ref     string
}

// ErrUnknownTarget is an action on a share or file this device doesn't have a record of.
var ErrUnknownTarget = errors.New("this computer has no record of that share or file")

// SetIgnored ignores the target's current status (on), or stops ignoring it, and logs it.
func (t *Tracker) SetIgnored(tg Target, on bool) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	h := t.st.Hubs[tg.Hub]
	if h == nil {
		return ErrUnknownTarget
	}
	verb := "stopped ignoring"
	if on {
		verb = "ignored"
	}
	switch {
	case tg.Ref != "":
		f := h.Files[tg.Ref]
		if f == nil {
			return ErrUnknownTarget
		}
		f.Ignored = ""
		if on {
			f.Ignored = f.Status
		}
		t.appendLocked(Event{Hub: tg.Hub, MountID: f.MountID, Ref: f.Ref, Name: fileName(f), Kind: "action", To: f.Status, Detail: verb + " " + string(f.Status)})
	default:
		s := h.Shares[tg.MountID]
		if s == nil {
			return ErrUnknownTarget
		}
		s.Ignored = ""
		if on {
			s.Ignored = s.Status
		}
		t.appendLocked(Event{Hub: tg.Hub, MountID: s.ID, Name: s.Name, Kind: "action", To: s.Status, Detail: verb + " " + string(s.Status)})
	}
	t.saveLocked()
	return nil
}

// AcceptChange makes a changed file's current contents its baseline (a referenced file, or a
// single-file share) and returns the new baseline.
func (t *Tracker) AcceptChange(tg Target) (Baseline, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	h := t.st.Hubs[tg.Hub]
	if h == nil {
		return Baseline{}, ErrUnknownTarget
	}
	now := t.now()
	if tg.Ref != "" {
		f := h.Files[tg.Ref]
		if f == nil {
			return Baseline{}, ErrUnknownTarget
		}
		if f.Status != StatusChanged || f.Current.FastHash == "" {
			return Baseline{}, errors.New("that file isn't marked as changed")
		}
		f.Baseline = f.Current
		t.appendLocked(Event{Hub: tg.Hub, MountID: f.MountID, Ref: f.Ref, Name: fileName(f), Kind: "action", From: f.Status, To: StatusOK, Detail: "accepted the new contents"})
		f.Status, f.Since, f.Detail, f.Ignored = StatusOK, now, "", ""
		t.saveLocked()
		return f.Baseline, nil
	}
	s := h.Shares[tg.MountID]
	if s == nil || s.File == nil {
		return Baseline{}, ErrUnknownTarget
	}
	if s.File.Status != StatusChanged || s.File.Current.FastHash == "" {
		return Baseline{}, errors.New("that file isn't marked as changed")
	}
	s.File.Baseline, s.File.Status, s.File.Detail = s.File.Current, StatusOK, ""
	t.appendLocked(Event{Hub: tg.Hub, MountID: s.ID, Name: s.Name, Kind: "action", From: s.Status, To: StatusOK, Detail: "accepted the new contents"})
	s.Status, s.Since, s.Detail, s.Accept, s.Ignored = StatusOK, now, "", "", ""
	t.saveLocked()
	return s.File.Baseline, nil
}

// Repointed records that the hub now points a moved reference at newRel.
func (t *Tracker) Repointed(tg Target, newRel string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	h := t.st.Hubs[tg.Hub]
	if h == nil {
		return
	}
	f := h.Files[tg.Ref]
	if f == nil {
		return
	}
	t.appendLocked(Event{Hub: tg.Hub, MountID: f.MountID, Ref: f.Ref, Name: fileName(f), Kind: "action", From: f.Status, To: StatusOK,
		Detail: "pointed it at its new place, " + newRel + " (was " + f.Path + ")"})
	f.Path, f.NewPath, f.Status, f.Since, f.Detail, f.Ignored = newRel, "", StatusOK, t.now(), "", ""
	if f.Current.FileID != "" {
		f.Baseline.FileID = f.Current.FileID
	}
	t.saveLocked()
}

// ForgetShare drops a share the user removed from the hub, and logs it.
func (t *Tracker) ForgetShare(hub, mountID, detail string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	h := t.st.Hubs[hub]
	if h == nil {
		return
	}
	s := h.Shares[mountID]
	if s == nil {
		return
	}
	t.appendLocked(Event{Hub: hub, MountID: mountID, Name: s.Name, Kind: "action", From: s.Status, Detail: detail})
	delete(h.Shares, mountID)
	for k, f := range h.Files {
		if f.MountID == mountID {
			delete(h.Files, k)
		}
	}
	t.saveLocked()
}

// LogAction writes an action to the event log.
func (t *Tracker) LogAction(tg Target, name, detail string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.appendLocked(Event{Hub: tg.Hub, MountID: tg.MountID, Ref: tg.Ref, Name: name, Kind: "action", Detail: detail})
}

// Share returns a copy of a share's record.
func (t *Tracker) Share(hub, mountID string) (ShareRecord, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if h := t.st.Hubs[hub]; h != nil {
		if s := h.Shares[mountID]; s != nil {
			c := *s
			if s.File != nil {
				f := *s.File
				c.File = &f
			}
			return c, true
		}
	}
	return ShareRecord{}, false
}

// File returns a copy of a reference's record.
func (t *Tracker) File(hub, ref string) (FileRecord, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if h := t.st.Hubs[hub]; h != nil {
		if f := h.Files[ref]; f != nil {
			return *f, true
		}
	}
	return FileRecord{}, false
}

// LastFileCheck is when hub's last file pass ran (zero if never).
func (t *Tracker) LastFileCheck(hub string) time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	if h := t.st.Hubs[hub]; h != nil {
		return h.LastFileCheck
	}
	return time.Time{}
}

// Hub returns a copy of hub's record, with shares and files sorted by name and path.
func (t *Tracker) Hub(hub string) (shares []ShareRecord, files []FileRecord, lastCheck time.Time, checked int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	h := t.st.Hubs[hub]
	if h == nil {
		return nil, nil, time.Time{}, 0
	}
	for _, s := range h.Shares {
		c := *s
		if s.File != nil {
			f := *s.File
			c.File = &f
		}
		shares = append(shares, c)
	}
	for _, f := range h.Files {
		files = append(files, *f)
	}
	sort.Slice(shares, func(i, j int) bool {
		return strings.ToLower(shares[i].Name) < strings.ToLower(shares[j].Name)
	})
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return shares, files, h.LastFileCheck, h.FilesChecked
}

// Events returns the latest n events, newest first.
func (t *Tracker) Events(n int) []Event {
	if t.log == nil {
		return nil
	}
	ev, err := t.log.Recent(n)
	if err != nil {
		log.Printf("host health: reading the event log: %v", err)
	}
	for i, j := 0, len(ev)-1; i < j; i, j = i+1, j-1 {
		ev[i], ev[j] = ev[j], ev[i]
	}
	return ev
}
