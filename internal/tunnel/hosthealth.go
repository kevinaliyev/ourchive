package tunnel

import (
	"context"
	"errors"
	"log"
	"path"
	"strings"
	"time"

	"github.com/ourchive/ourchive/pkg/protocol"
)

// AgentControl is the host-health control-stream level this hub understands (design §11, phase
// 6): refs_request, file_health and mount_action. /api/health reports it as agent_control.
const AgentControl = 1

// handleHealthControl answers a machine's host-health messages on its control stream. Everything
// is scoped to that machine's own shares and references.
func (b *Broker) handleHealthControl(ctx context.Context, cn *ConnectedNode, env protocol.ControlEnvelope) {
	switch env.Type {
	case protocol.ControlRefsRequest:
		refs, err := b.fileRefs(ctx, cn.NodeID)
		reply := protocol.ControlEnvelope{Type: protocol.ControlRefs, ID: env.ID, Refs: refs}
		if err != nil {
			reply.Error = "could not list references"
			log.Printf("host health: listing references for %s: %v", cn.NodeID, err)
		}
		cn.sendControl(reply)
	case protocol.ControlFileHealth:
		b.recordFileHealth(ctx, cn.NodeID, env.Files)
	case protocol.ControlMountAction:
		reply := protocol.ControlEnvelope{Type: protocol.ControlActionResult, ID: env.ID}
		if env.Action == nil {
			reply.Error = "no action"
		} else if err := b.applyMountAction(ctx, cn.NodeID, *env.Action); err != nil {
			reply.Error = err.Error()
		} else if b.OnMountAction != nil {
			b.OnMountAction(ctx, cn.NodeID, *env.Action)
		}
		cn.sendControl(reply)
	}
}

// sendControl queues a message for the agent; a full queue drops it (the agent times out).
func (cn *ConnectedNode) sendControl(e protocol.ControlEnvelope) {
	select {
	case cn.ctrlCh <- e:
	default:
	}
}

// fileRefs lists the share links (unexpired) and tagged items on nodeID's mounts.
func (b *Broker) fileRefs(ctx context.Context, nodeID string) ([]protocol.FileRef, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	rows, err := b.store.DB.QueryContext(ctx, `
		SELECT slug, mount_id, rel_path, is_dir, fast_hash, size_bytes, title FROM share_links
		WHERE node_id = ? AND (expires_at IS NULL OR expires_at = '' OR expires_at > ?)
		ORDER BY created_at LIMIT ?`, nodeID, now, protocol.MaxFileRefs)
	if err != nil {
		return nil, err
	}
	var refs []protocol.FileRef
	for rows.Next() {
		r := protocol.FileRef{Kind: "share"}
		var isDir int
		if err := rows.Scan(&r.ID, &r.MountID, &r.Path, &isDir, &r.FastHash, &r.SizeBytes, &r.Label); err != nil {
			rows.Close()
			return nil, err
		}
		r.IsDir = isDir == 1
		refs = append(refs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	left := protocol.MaxFileRefs - len(refs)
	if left <= 0 {
		return refs, nil
	}
	rows, err = b.store.DB.QueryContext(ctx, `
		SELECT ti.id, ti.mount_id, ti.rel_path, ti.is_dir, ti.fast_hash, ti.size_bytes, t.slug
		FROM tagged_items ti JOIN tags t ON t.id = ti.tag_id
		WHERE ti.node_id = ? ORDER BY ti.created_at LIMIT ?`, nodeID, left)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		r := protocol.FileRef{Kind: "tag"}
		var isDir int
		if err := rows.Scan(&r.ID, &r.MountID, &r.Path, &isDir, &r.FastHash, &r.SizeBytes, &r.Label); err != nil {
			return nil, err
		}
		r.IsDir = isDir == 1
		refs = append(refs, r)
	}
	return refs, rows.Err()
}

// refTables maps a reference kind to its table and key column.
var refTables = map[string][2]string{
	"share": {"share_links", "slug"},
	"tag":   {"tagged_items", "id"},
}

// recordFileHealth stores a file pass's statuses on nodeID's share links and tagged items.
// status_changed_at moves only when the status changes. An ok result also refreshes the stored
// fast hash and size, so a change the owner accepted sticks.
func (b *Broker) recordFileHealth(ctx context.Context, nodeID string, files []protocol.FileHealth) {
	now := time.Now().UTC().Format(time.RFC3339)
	for i, f := range files {
		if i >= protocol.MaxFileRefs {
			break
		}
		t, ok := refTables[f.Kind]
		if !ok || !mountHealthStatuses[f.Status] {
			continue
		}
		detail := ""
		if f.Status == "moved" && f.NewPath != "" {
			detail = "moved to " + f.NewPath
			if len(detail) > 300 {
				detail = detail[:300]
			}
		}
		// SET expressions see the row as it was, so the CASE compares against the old status.
		_, _ = b.store.DB.ExecContext(ctx, `UPDATE `+t[0]+` SET status = ?, status_detail = ?,
			status_changed_at = CASE WHEN status != ? OR status_changed_at IS NULL THEN ? ELSE status_changed_at END
			WHERE `+t[1]+` = ? AND node_id = ? AND mount_id = ?`,
			f.Status, detail, f.Status, now, f.ID, nodeID, f.MountID)
		if f.Status == "ok" && f.FastHash != "" {
			_, _ = b.store.DB.ExecContext(ctx, `UPDATE `+t[0]+` SET fast_hash = ?, size_bytes = ?
				WHERE `+t[1]+` = ? AND node_id = ? AND mount_id = ? AND (fast_hash != ? OR size_bytes != ?)`,
				f.FastHash, f.SizeBytes, f.ID, nodeID, f.MountID, f.FastHash, f.SizeBytes)
		}
	}
}

// errNoSuchShare is an action on a share or reference that isn't this machine's.
var errNoSuchShare = errors.New("this hub has no such share on this machine")

// applyMountAction applies an owner action from the machine's Host health page to its own
// shares: relink (new local path, already approved on the machine), remove (the share record
// only), or repoint (a link or tag follows a moved file inside the same share).
func (b *Broker) applyMountAction(ctx context.Context, nodeID string, a protocol.MountAction) error {
	switch a.Action {
	case protocol.MountRelink:
		p := strings.TrimSpace(a.LocalPath)
		if p == "" || len(p) > 4096 {
			return errors.New("relink needs a path")
		}
		res, err := b.store.DB.ExecContext(ctx, `UPDATE mounts SET local_path = ? WHERE id = ? AND node_id = ?`, p, a.MountID, nodeID)
		if err != nil {
			return errors.New("could not save the new path")
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errNoSuchShare
		}
		log.Printf("host health: %s relinked share %s to a new path", nodeID, a.MountID)
		b.PushConfig(ctx, nodeID)
		return nil
	case protocol.MountRemove:
		res, err := b.store.DB.ExecContext(ctx, `DELETE FROM mounts WHERE id = ? AND node_id = ?`, a.MountID, nodeID)
		if err != nil {
			return errors.New("could not remove the share")
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errNoSuchShare
		}
		log.Printf("host health: %s removed share %s (the files stay on the machine)", nodeID, a.MountID)
		b.PushConfig(ctx, nodeID)
		return nil
	case protocol.MountRepoint:
		t, ok := refTables[a.RefKind]
		if !ok {
			return errors.New("unknown reference kind")
		}
		rel, ok := cleanSharePath(a.NewPath)
		if !ok {
			return errors.New("the new path must be inside the share")
		}
		now := time.Now().UTC().Format(time.RFC3339)
		res, err := b.store.DB.ExecContext(ctx, `UPDATE `+t[0]+` SET rel_path = ?, status = 'ok', status_detail = '', status_changed_at = ?
			WHERE `+t[1]+` = ? AND node_id = ? AND mount_id = ?`, rel, now, a.RefID, nodeID, a.MountID)
		if err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "unique") {
				return errors.New("the new path already has that tag")
			}
			return errors.New("could not update the reference")
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errNoSuchShare
		}
		return nil
	}
	return errors.New("unknown action")
}

// cleanSharePath accepts a forward-slash path inside a share.
func cleanSharePath(p string) (string, bool) {
	p = strings.TrimLeft(strings.ReplaceAll(strings.TrimSpace(p), `\`, "/"), "/")
	if p == "" || len(p) > 4096 || (len(p) >= 2 && p[1] == ':') {
		return "", false
	}
	c := path.Clean(p)
	if c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return "", false
	}
	return c, true
}
