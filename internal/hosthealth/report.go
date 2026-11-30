package hosthealth

import "time"

// Report is what the app's Host health page shows: this device's shares and referenced files on
// every hub it serves, and the event log. The engine builds it (agentcore.HostHealth).
type Report struct {
	Hubs []HubReport `json:"hubs"`
	// Events are the latest log entries, newest first.
	Events []Event `json:"events"`
	// GraceSeconds is hosts.missing_grace: how long a share must be missing or unavailable
	// before removing it is offered.
	GraceSeconds int64 `json:"grace_seconds"`
	// FileCheckSeconds is the file pass interval (the 6-hour rule).
	FileCheckSeconds int64 `json:"file_check_seconds"`
	// MovedLookup says whether this OS can find a moved file by its ID.
	MovedLookup bool   `json:"moved_lookup"`
	LogPath     string `json:"log_path,omitempty"`
}

// HubReport is one hub's part of the report.
type HubReport struct {
	HubURL   string `json:"hub_url"`
	NodeName string `json:"node_name,omitempty"`
	// Connected: the tunnel to the hub is up right now. Actions that change the hub need it.
	Connected bool `json:"connected"`
	// HubActions: the hub accepts relink, remove and repoint over the tunnel (agent_control >= 1).
	HubActions bool `json:"hub_actions"`
	// ReadOnly machines never write a marker, so "accept" for a folder isn't offered.
	ReadOnly      bool        `json:"read_only,omitempty"`
	LastFileCheck *time.Time  `json:"last_file_check,omitempty"`
	NextFileCheck *time.Time  `json:"next_file_check,omitempty"`
	FileCheckBusy bool        `json:"file_check_busy,omitempty"`
	FilesChecked  int         `json:"files_checked"`
	Shares        []ShareView `json:"shares"`
	// Files are the references that aren't ok.
	Files []FileView `json:"files"`
}

// ShareView is one share on the page.
type ShareView struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Kind    Kind      `json:"kind"`
	Path    string    `json:"path"`
	Status  Status    `json:"status"`
	Detail  string    `json:"detail,omitempty"`
	Since   time.Time `json:"since"`
	Ignored bool      `json:"ignored,omitempty"`
	// RemoveFrom is when removing the share will be (or was first) offered, for a missing or
	// unavailable share.
	RemoveFrom *time.Time `json:"remove_from,omitempty"`
	// NewPath is where a moved single-file share's file is now.
	NewPath string `json:"new_path,omitempty"`
	// Actions are the ones the page may offer now: remove, relink, accept, ignore, unignore.
	Actions []string `json:"actions"`
}

// FileView is one referenced file that isn't ok.
type FileView struct {
	Ref       string    `json:"ref"`
	MountID   string    `json:"mount_id"`
	ShareName string    `json:"share_name,omitempty"`
	Path      string    `json:"path"`
	IsDir     bool      `json:"is_dir,omitempty"`
	Label     string    `json:"label,omitempty"`
	Status    Status    `json:"status"`
	Detail    string    `json:"detail,omitempty"`
	Since     time.Time `json:"since"`
	Ignored   bool      `json:"ignored,omitempty"`
	NewPath   string    `json:"new_path,omitempty"`
	Actions   []string  `json:"actions"`
}

// ActionRequest is a click on the Host health page.
type ActionRequest struct {
	HubURL string `json:"hub_url"`
	// Action is remove, relink, accept, ignore, unignore or check-files.
	Action  string `json:"action"`
	MountID string `json:"mount_id,omitempty"`
	Ref     string `json:"ref,omitempty"`
	// Path is relink's new folder or file on this computer.
	Path string `json:"path,omitempty"`
}

// Action names.
const (
	ActionRemove     = "remove"
	ActionRelink     = "relink"
	ActionAccept     = "accept"
	ActionIgnore     = "ignore"
	ActionUnignore   = "unignore"
	ActionCheckFiles = "check-files"
)

// HubAbilities is what a hub connection allows for actions.
type HubAbilities struct {
	Connected  bool
	HubActions bool
	ReadOnly   bool
}

// ShareActions lists what may be offered for a share now. Removal comes only after the grace.
func ShareActions(s ShareRecord, now time.Time, grace time.Duration, a HubAbilities) []string {
	acts := []string{}
	if s.Status == StatusOK {
		return acts
	}
	hub := a.Connected && a.HubActions
	if ProposeRemoval(s.Status, s.Since, now, grace) && hub {
		acts = append(acts, ActionRemove)
	}
	if hub {
		acts = append(acts, ActionRelink)
	}
	switch s.Accept {
	case "marker":
		if !a.ReadOnly && s.Kind != KindFile {
			acts = append(acts, ActionAccept)
		}
	case "hash":
		acts = append(acts, ActionAccept)
	case "relink":
		if hub && s.File != nil && s.File.NewPath != "" {
			acts = append(acts, ActionAccept)
		}
	}
	if s.Ignored == s.Status {
		acts = append(acts, ActionUnignore)
	} else {
		acts = append(acts, ActionIgnore)
	}
	return acts
}

// FileActions lists what may be offered for a referenced file now.
func FileActions(f FileRecord, a HubAbilities) []string {
	acts := []string{}
	switch f.Status {
	case StatusOK, StatusUnavailable:
		return acts
	case StatusChanged:
		acts = append(acts, ActionAccept)
	case StatusMoved:
		if a.Connected && a.HubActions && f.NewPath != "" {
			acts = append(acts, ActionAccept)
		}
	}
	if f.Ignored == f.Status {
		acts = append(acts, ActionUnignore)
	} else {
		acts = append(acts, ActionIgnore)
	}
	return acts
}

// RemoveFrom is when removal is offered for a missing or unavailable share, or nil.
func RemoveFrom(s ShareRecord, grace time.Duration) *time.Time {
	if (s.Status != StatusMissing && s.Status != StatusUnavailable) || s.Since.IsZero() {
		return nil
	}
	t := s.Since.Add(grace)
	return &t
}
