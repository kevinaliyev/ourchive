package agentcore

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"

	"github.com/ourchive/ourchive/internal/agentstatus"
	"github.com/ourchive/ourchive/internal/compute"
	"github.com/ourchive/ourchive/internal/tunnel"
	"github.com/ourchive/ourchive/internal/vfs"
	"github.com/ourchive/ourchive/pkg/protocol"
)

func connectAndServe(
	ctx context.Context,
	cfgPath string,
	cfg *AgentConfig,
	cfgMu *sync.RWMutex,
	privKey ed25519.PrivateKey,
	computeCaps protocol.ComputeCapabilities,
	onConnected func(),
) error {
	// Handshake 2 (the signature in headers, bound to the hub) when the hub offers it; the
	// query-string handshake otherwise.
	var header http.Header
	var wsURL string
	var err error
	hubID, control := hubFeatures(ctx, cfg.HubURL)
	if hubID != "" {
		wsURL, header, err = buildTunnelRequest(cfg.HubURL, hubID, cfg.NodeID, privKey)
	} else {
		wsURL, err = buildTunnelURL(cfg.HubURL, cfg.NodeID, privKey)
	}
	if err != nil {
		return err
	}

	ws, err := dialTunnel(ctx, cfg.HubURL, wsURL, header)
	if err != nil {
		return err
	}

	connCtx, cancelConn := context.WithCancel(ctx)
	defer cancelConn()

	netConn := websocket.NetConn(connCtx, ws, websocket.MessageBinary)
	ycfg := yamux.DefaultConfig()
	ycfg.LogOutput = io.Discard
	session, err := yamux.Client(netConn, ycfg)
	if err != nil {
		_ = ws.Close(websocket.StatusInternalError, "yamux client error")
		return fmt.Errorf("yamux client: %w", err)
	}
	defer session.Close()

	// Open Stream 1: persistent JSON-line control channel.
	ctrlStream, err := session.Open()
	if err != nil {
		return fmt.Errorf("open control stream: %w", err)
	}
	defer ctrlStream.Close()

	// Shares this config had before folder approvals existed stay approved.
	cfgMu.RLock()
	existing := append([]protocol.FolderMount(nil), cfg.Mounts...)
	cfgMu.RUnlock()
	seedApprovals(cfgPath, existing)

	// Serve incoming Hub VFS streams (list, Range file streaming, uploads, mkdir, delete) over yamux.
	meter := vfs.NewTrafficMeter()
	vfsServer := vfs.NewAgentServer(func() vfs.ConfigSnapshot {
		cfgMu.RLock()
		defer cfgMu.RUnlock()
		mountsCopy := make([]protocol.FolderMount, len(cfg.Mounts))
		copy(mountsCopy, cfg.Mounts)
		return vfs.ConfigSnapshot{
			Paused:   cfg.Paused,
			ReadOnly: cfg.ReadOnly,
			// This hub's share of the device-wide cap, if one is set.
			UploadCapMbps: effectiveUploadCap(cfg.HubURL, cfg.UploadCapMbps),
			Mounts:        mountsCopy,
		}
	}, meter)
	// A folder or file picked in the native picker on this machine was chosen by the person here.
	vfsServer.OnPicked = func(path string) {
		if err := ApproveFolder(cfgPath, path); err != nil {
			log.Printf("could not approve picked %s: %v", path, err)
		}
	}
	vfsServer.Handle("POST /compute/convert", compute.NewConvertRunner(computeCaps))
	httpSrv := &http.Server{Handler: vfsServer}
	go func() {
		if err := httpSrv.Serve(session); err != nil && !strings.Contains(err.Error(), "closed") {
			log.Printf("agent vfs server stopped: %v", err)
		}
	}()
	defer httpSrv.Close()

	log.Printf("connected to hub %s as %q (%s)", cfg.HubURL, cfg.DisplayName, cfg.NodeID)
	cfgMu.RLock()
	joinCapPlan(cfg.HubURL, cfg.UploadCapMbps)
	cfgMu.RUnlock()
	defer leaveCapPlan(cfg.HubURL)

	var sendMu sync.Mutex
	enc := json.NewEncoder(ctrlStream)
	tracker := &usageTracker{hub: cfg.HubURL}

	// Host health's side of the connection: references, owner actions and the file pass.
	link := newHubLink(cfg.HubURL, control, func(env protocol.ControlEnvelope) error {
		sendMu.Lock()
		defer sendMu.Unlock()
		return enc.Encode(env)
	})
	link.snapshot = func() (string, []protocol.FolderMount, bool) {
		cfgMu.RLock()
		defer cfgMu.RUnlock()
		return cfgPath, append([]protocol.FolderMount(nil), cfg.Mounts...), cfg.ReadOnly
	}
	links.Store(cfg.HubURL, link)
	defer func() {
		links.CompareAndDelete(cfg.HubURL, link)
		link.close()
	}()
	sendManifest := func(msgType protocol.ControlMsgType) error {
		upBps, downBps := meter.Sample()
		// Re-check every heartbeat: an approval made in the app or the CLI, or a drive coming
		// back, takes effect without a new push from the hub.
		// The checks stat each folder, which can block for a long time on a sleeping network
		// drive, so they run on a copy without holding the lock file requests need.
		approved := currentApprovals(cfgPath)
		cfgMu.RLock()
		snap := *cfg
		snap.Mounts = append([]protocol.FolderMount(nil), cfg.Mounts...)
		cfgMu.RUnlock()
		checked := validateMounts(snap.Mounts, snap.AllowedBaseDirs, approved)
		cfgMu.Lock()
		if sameMounts(cfg.Mounts, snap.Mounts) { // a settings push may have replaced them meanwhile
			cfg.Mounts = checked
		}
		cfgMu.Unlock()
		snap.Mounts = checked
		manifest := buildManifest(&snap, computeCaps, upBps, downBps)
		manifest.Usage = tracker.record(meter)

		sendMu.Lock()
		defer sendMu.Unlock()
		return enc.Encode(protocol.ControlEnvelope{
			Type:     msgType,
			Manifest: &manifest,
		})
	}

	if err := sendManifest(protocol.ControlHello); err != nil {
		return fmt.Errorf("send hello: %w", err)
	}
	if onConnected != nil {
		onConnected()
	}
	go link.runFilePasses(connCtx)

	// Periodic heartbeat goroutine.
	hbDone := make(chan error, 1)
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-connCtx.Done():
				hbDone <- nil
				return
			case <-ticker.C:
			case <-link.poke:
			}
			if err := sendManifest(protocol.ControlHeartbeat); err != nil {
				hbDone <- err
				return
			}
		}
	}()

	// Listen for Hub -> Agent config pushes.
	scanner := bufio.NewScanner(ctrlStream)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		var env protocol.ControlEnvelope
		if err := json.Unmarshal(scanner.Bytes(), &env); err != nil {
			continue
		}
		if env.Type == protocol.ControlRefs || env.Type == protocol.ControlActionResult {
			link.deliver(env)
			continue
		}
		if env.Type == protocol.ControlConfigPush && env.Config != nil {
			cfgMu.Lock()
			cfg.Paused = env.Config.Paused
			cfg.UploadCapMbps = env.Config.UploadCapMbps
			setHubCap(cfg.HubURL, cfg.UploadCapMbps)
			cfg.AllowGroupCompute = env.Config.AllowGroupCompute
			cfg.Mounts = validateMounts(env.Config.Mounts, cfg.AllowedBaseDirs, currentApprovals(cfgPath))
			_ = SaveConfig(cfgPath, cfg)
			cfgMu.Unlock()

			log.Printf("applied config from hub (paused=%v, upload_cap=%dMbps, gpu=%v, mounts=%d)",
				env.Config.Paused, env.Config.UploadCapMbps, env.Config.AllowGroupCompute, len(env.Config.Mounts))
			_ = sendManifest(protocol.ControlHeartbeat)
		}
	}

	if err := scanner.Err(); err != nil {
		return err
	}
	return io.EOF
}

func buildManifest(cfg *AgentConfig, compute protocol.ComputeCapabilities, upBps, downBps int64) protocol.NodeManifest {
	status := protocol.NodeStatusOnline
	if cfg.Paused {
		status = protocol.NodeStatusPaused
	}
	comp := compute
	if !cfg.AllowGroupCompute {
		comp.Enabled = compute.FFmpegPath != ""
	}
	return protocol.NodeManifest{
		NodeID:      cfg.NodeID,
		DisplayName: cfg.DisplayName,
		OS:          runtime.GOOS,
		Arch:        runtime.GOARCH,
		Status:      status,
		Mounts:      withHealth(cfg.HubURL, cfg.Mounts, cfg.ReadOnly),
		Compute:     comp,
		Traffic: protocol.TrafficStats{
			UploadBps:     upBps,
			DownloadBps:   downBps,
			UploadCapMbps: cfg.UploadCapMbps,
		},
		UpdatedAt: time.Now().UTC(),
	}
}

// validateMounts decides which of the hub's mounts this machine serves: the path must be inside
// an --allow-dir when any is set, and approved on this machine (or inside an --allow-dir, which
// is the owner's own consent), and it must exist.
func validateMounts(mounts []protocol.FolderMount, allowedBaseDirs, approved []string) []protocol.FolderMount {
	out := make([]protocol.FolderMount, len(mounts))
	for i, m := range mounts {
		m.Rejected = false
		m.RejectMsg = ""
		m.NeedsApproval = false

		absPath, err := vfs.ExpandLocalPath(m.LocalPath)
		if err != nil {
			m.Rejected = true
			m.RejectMsg = "invalid path"
			out[i] = m
			continue
		}

		if len(allowedBaseDirs) > 0 {
			checkPath := absPath
			if evalPath, evalErr := filepath.EvalSymlinks(absPath); evalErr == nil {
				checkPath = evalPath
			}
			if !isWithinAllowedDirs(checkPath, allowedBaseDirs) {
				m.Rejected = true
				m.RejectMsg = "outside local allowed_base_dirs policy"
				out[i] = m
				continue
			}
		}

		norm := absPath
		if n, err := normalizeLocalPath(absPath); err == nil {
			norm = n
		}
		if !isApproved(approved, norm) && !(len(allowedBaseDirs) > 0 && isWithinAllowedDirs(norm, allowedBaseDirs)) {
			m.Rejected = true
			m.NeedsApproval = true
			m.RejectMsg = NotApprovedMsg
			out[i] = m
			continue
		}

		info, err := os.Stat(absPath)
		if err != nil {
			m.Rejected = true
			m.RejectMsg = "path not found on this machine (" + absPath + ")"
			out[i] = m
			continue
		}
		if m.Kind == "file" {
			if info.IsDir() {
				m.Rejected = true
				m.RejectMsg = "expected a file, got a directory"
				out[i] = m
				continue
			}
		} else {
			if !info.IsDir() {
				// Auto-treat explicit file paths as single-file references.
				m.Kind = "file"
			} else {
				m.Kind = "folder"
			}
		}

		out[i] = m
	}
	return out
}

func isWithinAllowedDirs(target string, allowed []string) bool {
	targetNorm := strings.ToLower(filepath.Clean(target))
	for _, base := range allowed {
		baseNorm := strings.ToLower(filepath.Clean(base))
		if targetNorm == baseNorm {
			return true
		}
		if strings.HasPrefix(targetNorm, baseNorm+string(os.PathSeparator)) {
			return true
		}
	}
	return false
}

func buildTunnelURL(hubURL, nodeID string, priv ed25519.PrivateKey) (string, error) {
	u, err := url.Parse(hubURL)
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	default:
		u.Scheme = "ws"
	}
	u.Path = "/api/agent/tunnel"
	ts := time.Now().Unix()
	q := u.Query()
	q.Set("node_id", nodeID)
	q.Set("ts", fmt.Sprintf("%d", ts))
	q.Set("sig", tunnel.SignHandshake(nodeID, ts, priv))
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// buildTunnelRequest makes handshake 2: the tunnel URL carries nothing secret, and the signature,
// bound to the hub's ID, goes in headers, so it stays out of proxy logs and can't open the
// machine's tunnel on another hub.
func buildTunnelRequest(hubURL, hubID, nodeID string, priv ed25519.PrivateKey) (string, http.Header, error) {
	u, err := url.Parse(hubURL)
	if err != nil {
		return "", nil, err
	}
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	u.Path = "/api/agent/tunnel"
	u.RawQuery = ""
	ts := time.Now().Unix()
	nb := make([]byte, 16)
	if _, err := rand.Read(nb); err != nil {
		return "", nil, err
	}
	nonce := base64.RawURLEncoding.EncodeToString(nb)
	h := http.Header{}
	h.Set(tunnel.HeaderNode, nodeID)
	h.Set(tunnel.HeaderTS, strconv.FormatInt(ts, 10))
	h.Set(tunnel.HeaderNonce, nonce)
	h.Set(tunnel.HeaderSig, tunnel.SignHandshake2(hubID, nodeID, nonce, ts, priv))
	return u.String(), h, nil
}

// handshakeHubID returns the hub's ID when it accepts handshake 2, and "" for older hubs or when
// /api/health doesn't answer (the dial then reports the real problem).
func handshakeHubID(ctx context.Context, hubURL string) string {
	id, _ := hubFeatures(ctx, hubURL)
	return id
}

// hubFeatures reads /api/health once per connection: the hub's ID when it accepts handshake 2,
// and its host-health control level (agent_control; 0 for older hubs).
func hubFeatures(ctx context.Context, hubURL string) (hubID string, control int) {
	hctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var health struct {
		HubID          string `json:"hub_id"`
		AgentHandshake int    `json:"agent_handshake"`
		AgentControl   int    `json:"agent_control"`
	}
	if err := hubJSON(hctx, http.DefaultClient, http.MethodGet, strings.TrimRight(hubURL, "/")+"/api/health", nil, &health, http.StatusOK); err != nil {
		return "", 0
	}
	if health.AgentHandshake >= 2 {
		hubID = health.HubID
	}
	return hubID, health.AgentControl
}

// dialTimeout bounds one tunnel handshake. A variable so tests can shorten it.
var dialTimeout = 15 * time.Second

// RejectedError is a handshake the hub refused in a way that retrying with the same key can't
// fix; Reason is agentstatus.RejectedUnknownNode or RejectedKeyMismatch. The Runner stops
// retrying that hub until the machine is connected again or Retry is used.
type RejectedError struct {
	Reason string
	msg    string
}

func (e *RejectedError) Error() string { return e.msg }

// dialTunnel opens the tunnel WebSocket. Its errors name the hub's host but never the signed
// URL, so they can be shown to the user and logged as they are.
func dialTunnel(ctx context.Context, hubURL, wsURL string, header http.Header) (*websocket.Conn, error) {
	dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	var opts *websocket.DialOptions
	if header != nil {
		opts = &websocket.DialOptions{HTTPHeader: header}
	}
	ws, resp, err := websocket.Dial(dialCtx, wsURL, opts)
	if err == nil {
		return ws, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return nil, describeDialError(hubURL, resp, err)
}

func describeDialError(hubURL string, resp *http.Response, err error) error {
	host := hubURL
	if u, perr := url.Parse(hubURL); perr == nil && u.Host != "" {
		host = u.Host
	}
	if resp != nil && resp.StatusCode != http.StatusSwitchingProtocols {
		body := ""
		if resp.Body != nil {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			body = strings.TrimSpace(string(b))
			body, _, _ = strings.Cut(body, "\n")
			body = strings.TrimSpace(body)
		}
		if resp.StatusCode == http.StatusUnauthorized {
			switch body {
			case "unknown node":
				return &RejectedError{Reason: agentstatus.RejectedUnknownNode,
					msg: host + " doesn't know this machine any more. It was removed, or the hub was reset."}
			case "invalid signature":
				return &RejectedError{Reason: agentstatus.RejectedKeyMismatch,
					msg: host + " has a different key for this machine. It was probably reconnected from another install."}
			case "device revoked":
				return &RejectedError{Reason: agentstatus.RejectedDeviceRevoked,
					msg: host + " no longer accepts this server: its owner removed it from their devices. Pair it again to reconnect."}
			}
		}
		if body == "" || len(body) > 200 || strings.HasPrefix(body, "<") {
			return fmt.Errorf("%s refused the connection (HTTP %d)", host, resp.StatusCode)
		}
		return fmt.Errorf("%s refused the connection (HTTP %d: %s)", host, resp.StatusCode, body)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("can't reach %s: no answer within %s", host, dialTimeout)
	}
	var uerr *url.Error
	if errors.As(err, &uerr) {
		return fmt.Errorf("can't reach %s: %w", host, uerr.Err)
	}
	return fmt.Errorf("can't reach %s: %w", host, err)
}

// sameMounts reports whether two mount lists name the same mounts and paths in the same order.
func sameMounts(a, b []protocol.FolderMount) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].LocalPath != b[i].LocalPath || a[i].Enabled != b[i].Enabled {
			return false
		}
	}
	return true
}
