package protocol

import "time"

// NodeStatus represents the live connectivity state of a contributor machine.
type NodeStatus string

const (
	NodeStatusOnline  NodeStatus = "online"
	NodeStatusOffline NodeStatus = "offline"
	NodeStatusPaused  NodeStatus = "paused"
)

// ComputeCapabilities advertises local encoding/transcoding hardware on an Agent.
type ComputeCapabilities struct {
	Enabled       bool     `json:"enabled"`
	FFmpegPath    string   `json:"ffmpeg_path,omitempty"`
	CPUModel      string   `json:"cpu_model,omitempty"`
	GPUModel      string   `json:"gpu_model,omitempty"`
	GPUModels     []string `json:"gpu_models,omitempty"`
	HWEncoders    []string `json:"hw_encoders,omitempty"` // e.g. h264_nvenc, hevc_nvenc, av1_nvenc
	CPUCores      int      `json:"cpu_cores"`
	MaxConcurrent int      `json:"max_concurrent"`
	ActiveJobs    int      `json:"active_jobs"`
}

// TrafficStats reports human-friendly upload/download throughput for a node.
type TrafficStats struct {
	UploadBps     int64 `json:"upload_bps"`
	DownloadBps   int64 `json:"download_bps"`
	UploadCapMbps int   `json:"upload_cap_mbps"`
}

// FolderMount describes a single local folder or individual file exposed by an Agent.
type FolderMount struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	LocalPath  string `json:"local_path"`
	Kind       string `json:"kind,omitempty"`       // "folder" (default) | "file"
	Visibility string `json:"visibility,omitempty"` // "inherit" (default) | "open" | "private"
	Access     string `json:"access,omitempty"`     // effective access for viewer: "all" | "view" | "download"
	Enabled    bool   `json:"enabled"`
	AllowSync  bool   `json:"allow_sync"`
	TotalBytes int64  `json:"total_bytes,omitempty"`
	Rejected   bool   `json:"rejected,omitempty"`
	RejectMsg  string `json:"reject_msg,omitempty"`
	// NeedsApproval marks a share the machine refuses because its owner hasn't approved the
	// folder on that machine.
	NeedsApproval bool `json:"needs_approval,omitempty"`
	// Health is the agent's host-health check of the mount root (design §11): "ok",
	// "unavailable", "missing", "replaced", "moved" or "changed". Empty from older agents.
	Health       string `json:"health,omitempty"`
	HealthDetail string `json:"health_detail,omitempty"`
	// HealthSince is when the hub last saw the status change (RFC 3339), from the hub's records.
	HealthSince string `json:"health_since,omitempty"`
}

// NodeManifest is sent by the Agent on registration and periodic heartbeats.
type NodeManifest struct {
	NodeID      string              `json:"node_id"`
	DisplayName string              `json:"display_name"`
	OS          string              `json:"os"`
	Arch        string              `json:"arch"`
	Status      NodeStatus          `json:"status"`
	Mounts      []FolderMount       `json:"mounts"`
	Compute     ComputeCapabilities `json:"compute"`
	Traffic     TrafficStats        `json:"traffic"`
	// Usage is this machine's traffic for this hub, in bytes (phase 7). Nil from older agents.
	Usage     *UsageReport `json:"usage,omitempty"`
	UpdatedAt time.Time    `json:"updated_at"`
}

// UsageReport is a machine's traffic totals for one hub: today (UTC) and the last 30 days.
// "Up" is what the machine served, "down" what it received.
type UsageReport struct {
	TodayUpBytes   int64 `json:"today_up_bytes"`
	TodayDownBytes int64 `json:"today_down_bytes"`
	MonthUpBytes   int64 `json:"month_up_bytes"`
	MonthDownBytes int64 `json:"month_down_bytes"`
}

// NodeConfigUpdate is pushed from the Hub to a connected Agent whenever the
// contributor edits their settings in the Web UI's Contribution settings pane.
type NodeConfigUpdate struct {
	Paused            bool          `json:"paused"`
	UploadCapMbps     int           `json:"upload_cap_mbps"`
	AllowGroupCompute bool          `json:"allow_group_compute"`
	Mounts            []FolderMount `json:"mounts"`
}

// ControlMsgType identifies messages exchanged on yamux stream 1 (control channel).
type ControlMsgType string

const (
	ControlHello      ControlMsgType = "hello"
	ControlHeartbeat  ControlMsgType = "heartbeat"
	ControlConfigPush ControlMsgType = "config_push"
	ControlConfigAck  ControlMsgType = "config_ack"

	// Host health (design §11, phase 6). Hubs that understand these report agent_control >= 1 in
	// /api/health; older hubs ignore them.

	// ControlRefsRequest (agent → hub) asks which files the hub references on this machine.
	ControlRefsRequest ControlMsgType = "refs_request"
	// ControlRefs (hub → agent) answers it, with the request's ID.
	ControlRefs ControlMsgType = "refs"
	// ControlFileHealth (agent → hub) carries a file pass's results.
	ControlFileHealth ControlMsgType = "file_health"
	// ControlMountAction (agent → hub) is an owner action from the app's Host health page.
	ControlMountAction ControlMsgType = "mount_action"
	// ControlActionResult (hub → agent) answers a mount action, with its ID.
	ControlActionResult ControlMsgType = "action_result"
)

// ControlEnvelope is the JSON-line framed message sent over the control stream.
type ControlEnvelope struct {
	Type     ControlMsgType    `json:"type"`
	Manifest *NodeManifest     `json:"manifest,omitempty"`
	Config   *NodeConfigUpdate `json:"config,omitempty"`
	Error    string            `json:"error,omitempty"`
	// ID pairs a request (refs_request, mount_action) with its answer (refs, action_result).
	ID     string       `json:"id,omitempty"`
	Refs   []FileRef    `json:"refs,omitempty"`
	Files  []FileHealth `json:"files,omitempty"`
	Action *MountAction `json:"action,omitempty"`
}

// MaxFileRefs bounds the references a hub sends for one machine.
const MaxFileRefs = 5000

// FileRef is a file or folder a hub references on one of the machine's shares: a share link
// ("share", ID = slug) or a tagged item ("tag", ID = tagged item ID).
type FileRef struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	MountID string `json:"mount_id"`
	// Path is the forward-slash path inside the share.
	Path      string `json:"path"`
	IsDir     bool   `json:"is_dir,omitempty"`
	FastHash  string `json:"fast_hash,omitempty"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
	// Label is how the hub names it: a share link's title, or a tag's slug.
	Label string `json:"label,omitempty"`
}

// FileHealth is one reference's result in a file pass: "ok", "unavailable", "missing",
// "replaced", "moved" or "changed".
type FileHealth struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	MountID string `json:"mount_id"`
	Status  string `json:"status"`
	// NewPath is where a moved file is now, inside the same share.
	NewPath string `json:"new_path,omitempty"`
	// FastHash and SizeBytes are the file's current ones, sent with "ok" so the hub's record
	// follows a change the owner accepted.
	FastHash  string `json:"fast_hash,omitempty"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
}

// Mount actions an owner can take from the app's Host health page.
const (
	// MountRelink points a share at another path on the machine (already approved there).
	MountRelink = "relink"
	// MountRemove removes the share record (never anything on disk).
	MountRemove = "remove"
	// MountRepoint points a share link or tagged item at the new path of a moved file.
	MountRepoint = "repoint"
)

// MountAction is one owner action sent over the machine's own tunnel. Hubs apply it only to that
// machine's own shares and references.
type MountAction struct {
	Action  string `json:"action"`
	MountID string `json:"mount_id"`
	// LocalPath is relink's new path on the machine.
	LocalPath string `json:"local_path,omitempty"`
	// RefKind, RefID and NewPath name repoint's reference and its new path inside the share.
	RefKind string `json:"ref_kind,omitempty"`
	RefID   string `json:"ref_id,omitempty"`
	NewPath string `json:"new_path,omitempty"`
}

// EnrollRequest is sent by `ourchive-agent enroll` to bind an Ed25519 keypair to a node.
type EnrollRequest struct {
	Token       string              `json:"token"`
	DisplayName string              `json:"display_name"`
	PublicKey   string              `json:"public_key"` // base64-encoded Ed25519 public key
	OS          string              `json:"os"`
	Arch        string              `json:"arch"`
	Compute     ComputeCapabilities `json:"compute"`
}

// EnrollResponse is returned by the Hub after successful enrollment.
type EnrollResponse struct {
	NodeID      string `json:"node_id"`
	DisplayName string `json:"display_name"`
	// Reconnected is true when the token re-keyed an existing node instead of creating one.
	Reconnected bool `json:"reconnected,omitempty"`
}

// FileEntry represents a file or directory inside a shared mount.
type FileEntry struct {
	Name     string   `json:"name"`
	Path     string   `json:"path"` // forward-slash relative path inside the mount
	IsDir    bool     `json:"is_dir"`
	Size     int64    `json:"size"`
	ModTime  string   `json:"mod_time"`
	MimeType string   `json:"mime_type"`
	Tags     []string `json:"tags,omitempty"`
}

// ListResponse is returned by Agent and Hub VFS directory listings.
type ListResponse struct {
	Path    string      `json:"path"`
	Entries []FileEntry `json:"entries"`
}
