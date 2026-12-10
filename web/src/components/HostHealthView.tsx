/**
 * HostHealthView — the app's Host health page (design §11). It lists this computer's shared
 * folders and files on every hub it shares with, the files those hubs point to (share links,
 * tags) that need a look, and this computer's event log. App only: hubs never see the page, they
 * only get status fields.
 *
 * Every action needs a click. Removing a share is offered only once it has been missing or
 * unavailable for longer than hosts.missing_grace, and nothing here deletes or moves anything on
 * the disk: removing, relinking and following a move change the hub's records, and "Use this
 * folder" rewrites only the hidden marker file.
 */
import { FormEvent, useCallback, useEffect, useState } from "react";
import { Activity, FileText, Folder, FolderOpen, RefreshCw } from "lucide-react";
import { askConfirm } from "./Dialogs";
import { ModalDialog } from "./ModalDialog";
import {
  clientBridge,
  HealthStatus,
  HostHealthActionRequest,
  HostHealthEvent,
  HostHealthFile,
  HostHealthHub,
  HostHealthReport,
  HostHealthShare,
  hostHealthBridge,
  useClientState,
} from "../platform";

function statusLabel(s: HealthStatus | undefined, kind: "folder" | "file" = "folder"): string {
  switch (s) {
    case "ok":
      return "OK";
    case "unavailable":
      return "Drive unavailable";
    case "missing":
      return kind === "file" ? "File missing" : "Folder missing";
    case "replaced":
      return kind === "file" ? "Different file" : "Different folder";
    case "moved":
      return "Moved";
    case "changed":
      return "Changed";
  }
  return s ?? "";
}

function when(iso?: string): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  return d.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
}

function ago(iso?: string): string {
  if (!iso) return "never";
  const ms = Date.now() - Date.parse(iso);
  if (!Number.isFinite(ms)) return "";
  if (ms < 60_000) return "just now";
  if (ms < 3_600_000) return `${Math.round(ms / 60_000)} min ago`;
  if (ms < 86_400_000) return `${Math.round(ms / 3_600_000)} h ago`;
  const days = Math.round(ms / 86_400_000);
  return `${days} ${days === 1 ? "day" : "days"} ago`;
}

function duration(seconds: number): string {
  const plural = (n: number, unit: string) => `${n} ${unit}${n === 1 ? "" : "s"}`;
  if (seconds >= 86_400 && seconds % 86_400 === 0) return plural(seconds / 86_400, "day");
  if (seconds >= 3_600 && seconds % 3_600 === 0) return plural(seconds / 3_600, "hour");
  if (seconds >= 60) return plural(Math.round(seconds / 60), "minute");
  return plural(seconds, "second");
}

function hostOf(url?: string): string {
  try {
    return url ? new URL(url).host : "";
  } catch {
    return url ?? "";
  }
}

function errText(err: unknown): string {
  return err instanceof Error ? err.message : String(err);
}

function eventText(e: HostHealthEvent): string {
  switch (e.kind) {
    case "status":
      return e.from
        ? `${statusLabel(e.from)} → ${statusLabel(e.to)}${e.detail ? `: ${e.detail}` : ""}`
        : `${statusLabel(e.to)}${e.detail ? `: ${e.detail}` : ""}`;
    case "removed":
      return e.detail ?? "No longer checked here";
    default:
      return e.detail ?? "";
  }
}

interface Relinking {
  hub: HostHealthHub;
  share: HostHealthShare;
}

export function HostHealthView() {
  const clientState = useClientState();
  const [report, setReport] = useState<HostHealthReport | null>(null);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [busy, setBusy] = useState("");
  const [relinking, setRelinking] = useState<Relinking | null>(null);
  const [relinkPath, setRelinkPath] = useState("");

  const load = useCallback(async () => {
    try {
      setReport(await hostHealthBridge.report());
      setError((e) => (e.startsWith("Couldn't read") ? "" : e));
    } catch (err) {
      setError(`Couldn't read this computer's host health: ${errText(err)}`);
    }
  }, []);

  useEffect(() => {
    void load();
    const timer = window.setInterval(() => void load(), 5000);
    return () => window.clearInterval(timer);
  }, [load]);

  const hubName = (url: string) => clientState?.hubs.find((h) => h.url === url)?.name || hostOf(url);

  async function act(key: string, req: HostHealthActionRequest) {
    setBusy(key);
    setNotice("");
    setError("");
    try {
      const res = await hostHealthBridge.act(req);
      if (res.message) setNotice(res.message);
    } catch (err) {
      setError(errText(err));
    } finally {
      setBusy("");
      await load();
    }
  }

  async function shareAction(hub: HostHealthHub, s: HostHealthShare, action: string) {
    const key = `${hub.hub_url}|${s.id}`;
    const req: HostHealthActionRequest = { hub_url: hub.hub_url, mount_id: s.id, action: action as HostHealthActionRequest["action"] };
    const what = s.kind === "file" ? "file" : "folder";
    switch (action) {
      case "relink":
        setRelinkPath(s.new_path || s.path);
        setRelinking({ hub, share: s });
        return;
      case "remove":
        if (
          !(await askConfirm(
            `"${s.name}" has been ${s.status === "missing" ? "missing" : "unavailable"} since ${when(s.since)}.\n\n` +
              `Remove this share from ${hubName(hub.hub_url)}? Nothing on this computer is deleted, but links and tags that point into it stop working. ` +
              `You can share the ${what} again later.`,
            { title: "Remove share", confirmLabel: "Remove share", danger: true },
          ))
        )
          return;
        break;
      case "accept":
        if (
          s.status === "replaced" &&
          !(await askConfirm(
            `${s.path}\n\n${s.detail ? `${s.detail[0].toUpperCase()}${s.detail.slice(1)}. ` : ""}` +
              `Use it as "${s.name}" on ${hubName(hub.hub_url)}? Its hidden .ourchive-mount marker is rewritten for this share; nothing else in the folder changes.`,
            { title: "Use this folder", confirmLabel: "Use this folder" },
          ))
        )
          return;
        if (
          s.status === "moved" &&
          !(await askConfirm(
            `"${s.name}" is now at\n\n${s.new_path}\n\nShare it from there? The new place is approved for ${hubName(hub.hub_url)}; the file itself isn't touched.`,
            { title: "Follow the move", confirmLabel: "Follow it" },
          ))
        )
          return;
        break;
    }
    await act(key, req);
  }

  async function fileAction(hub: HostHealthHub, f: HostHealthFile, action: string) {
    const key = `${hub.hub_url}|${f.ref}`;
    const req: HostHealthActionRequest = { hub_url: hub.hub_url, ref: f.ref, action: action as HostHealthActionRequest["action"] };
    if (
      action === "accept" &&
      f.status === "moved" &&
      !(await askConfirm(
        `${f.label ? `"${f.label}": ` : ""}${f.path} is now at ${f.new_path}${f.share_name ? `, still inside "${f.share_name}"` : ""}.\n\n` +
          `Point ${f.ref.startsWith("tag:") ? "the tag" : "the share link"} at its new place on ${hubName(hub.hub_url)}? The file itself isn't touched.`,
        { title: "Follow the move", confirmLabel: "Follow it" },
      ))
    )
      return;
    await act(key, req);
  }

  // The picker opens over the app's window; what's picked here is approved for that hub.
  async function browseRelink() {
    if (!relinking) return;
    try {
      const res = await clientBridge.pickLocal(relinking.hub.hub_url, relinking.share.kind);
      if (res.path) setRelinkPath(res.path);
    } catch (err) {
      setError(errText(err));
    }
  }

  async function submitRelink(e: FormEvent) {
    e.preventDefault();
    if (!relinking) return;
    const { hub, share } = relinking;
    setRelinking(null);
    await act(`${hub.hub_url}|${share.id}`, { hub_url: hub.hub_url, mount_id: share.id, action: "relink", path: relinkPath.trim() });
  }

  if (!report) {
    return (
      <section className="card empty-card">
        {error ? <div className="status-banner" role="alert">{error}</div> : <div className="empty-copy">Reading this computer's host health…</div>}
      </section>
    );
  }

  const shareCount = report.hubs.reduce((n, h) => n + h.shares.length, 0);
  const attention = report.hubs.reduce(
    (n, h) => n + h.shares.filter((s) => s.status !== "ok" && !s.ignored).length + h.files.filter((f) => !f.ignored).length,
    0,
  );

  return (
    <div className="section-stack">
      {error && (
        <div className="status-banner health-error" role="alert">
          {error}
        </div>
      )}
      {notice && (
        <div className="status-banner" role="status">
          {notice}
        </div>
      )}

      <section className="card">
        <div className="section-head" style={{ marginBottom: 8 }}>
          <h2 className="section-title">
            <Activity size={16} strokeWidth={1.6} />
            {attention > 0 ? `${attention} ${attention === 1 ? "thing needs" : "things need"} a look` : "Everything checks out"}
          </h2>
          <span className="tag-chip mono">
            {shareCount} {shareCount === 1 ? "share" : "shares"} · {report.hubs.length} {report.hubs.length === 1 ? "hub" : "hubs"}
          </span>
        </div>
        <p className="page-sub" style={{ margin: 0 }}>
          This computer checks its shared folders every few seconds, and the files hubs point to (share links, tags) every{" "}
          {duration(report.file_check_seconds)}. Removing a share is only offered after it has been missing or unavailable for{" "}
          {duration(report.grace_seconds)} (<span className="mono">hosts.missing_grace</span>). Nothing here deletes or moves files on this
          computer.
        </p>
      </section>

      {report.hubs.length === 0 && (
        <section className="card empty-card">
          <Folder className="muted-icon" size={28} strokeWidth={1.4} />
          <div className="empty-title">Nothing shared from this computer yet</div>
          <p className="empty-copy">Folders you share with a hub from this computer show up here, with their health.</p>
        </section>
      )}

      {report.hubs.map((hub) => (
        <section key={hub.hub_url} className="card">
          <div className="section-head">
            <div>
              <h2 className="section-title">{hubName(hub.hub_url)}</h2>
              <div className="field-hint">
                {hub.node_name ? `As "${hub.node_name}" · ` : ""}
                {hub.connected ? "Connected" : "Not connected right now"}
                {hub.read_only ? " · read-only" : ""}
              </div>
            </div>
            <div style={{ display: "flex", alignItems: "center", gap: 10, flexWrap: "wrap", justifyContent: "flex-end" }}>
              <span className="field-hint" title={hub.next_file_check ? `Next check ${when(hub.next_file_check)}` : undefined}>
                {hub.file_check_busy
                  ? "Checking files…"
                  : `Files checked ${ago(hub.last_file_check)}${hub.last_file_check ? ` (${hub.files_checked})` : ""}`}
              </span>
              <button
                type="button"
                className="btn btn-sm"
                disabled={!hub.connected || hub.file_check_busy || busy === `${hub.hub_url}|check`}
                onClick={() => void act(`${hub.hub_url}|check`, { hub_url: hub.hub_url, action: "check-files" })}
              >
                <RefreshCw size={13} strokeWidth={1.6} />
                <span>Check files now</span>
              </button>
              <button
                type="button"
                className={`btn btn-sm${hub.connected ? "" : " btn-danger"}`}
                disabled={busy === `${hub.hub_url}|remove-hub`}
                onClick={async () => {
                  const label = hubName(hub.hub_url);
                  if (
                    !(await askConfirm(
                      `Stop this computer from connecting to ${label}? Its local hub configuration will be removed from the agent; none of your folders or files on disk will be deleted.`,
                      {
                        title: "Remove hub from agent",
                        confirmLabel: "Remove hub",
                        danger: true,
                      }
                    ))
                  ) {
                    return;
                  }
                  setBusy(`${hub.hub_url}|remove-hub`);
                  setError("");
                  setNotice("");
                  try {
                    await clientBridge.removeAgentHub(hub.hub_url);
                    setNotice(`Removed ${label} from this computer's agent.`);
                    await load();
                  } catch (e) {
                    setError(e instanceof Error ? e.message : "Could not remove hub");
                  } finally {
                    setBusy("");
                  }
                }}
              >
                <span>Remove hub</span>
              </button>
            </div>
          </div>

          {!hub.hub_actions && hub.connected && (
            <p className="field-hint" style={{ marginTop: 0 }}>
              This hub can't take changes from here yet (it needs updating), so Relink and Remove aren't offered. Contribution still works.
            </p>
          )}

          {hub.shares.length === 0 ? (
            <div className="mounts-empty">No folders or files shared from this computer.</div>
          ) : (
            <ul className="mount-list">
              {hub.shares.map((s) => {
                const problem = s.status !== "ok";
                const key = `${hub.hub_url}|${s.id}`;
                return (
                  <li key={s.id} className={`mount-item ${problem && !s.ignored ? "rejected" : ""}`}>
                    <div className="mount-info">
                      <div className="mount-name-row" style={{ flexWrap: "wrap" }}>
                        {s.kind === "file" ? <FileText size={14} strokeWidth={1.6} /> : <Folder size={14} strokeWidth={1.6} />}
                        <span className="mount-name">{s.name}</span>
                        {problem ? (
                          <span className="reject-badge" title={s.detail || undefined}>
                            {statusLabel(s.status, s.kind)} since {when(s.since)}
                          </span>
                        ) : (
                          <span className="tag-chip mono">OK</span>
                        )}
                        {s.ignored && <span className="tag-chip">Ignored</span>}
                      </div>
                      <div className="mount-path mono">{s.path}</div>
                      {problem && s.detail && <div className="field-hint">{s.detail[0].toUpperCase() + s.detail.slice(1)}</div>}
                      {problem && s.remove_from && !s.actions.includes("remove") && (
                        <div className="field-hint">
                          Removing it is offered from {when(s.remove_from)}, if it's still {s.status === "missing" ? "missing" : "unavailable"}.
                        </div>
                      )}
                    </div>
                    {s.actions.length > 0 && (
                      <div className="mount-actions" style={{ flexWrap: "wrap", justifyContent: "flex-end" }}>
                        {s.actions.includes("relink") && (
                          <button type="button" className="btn btn-sm" disabled={busy === key} onClick={() => void shareAction(hub, s, "relink")}>
                            Relink…
                          </button>
                        )}
                        {s.actions.includes("accept") && (
                          <button type="button" className="btn btn-sm" disabled={busy === key} onClick={() => void shareAction(hub, s, "accept")}>
                            {s.status === "replaced" ? "Use this folder…" : s.status === "moved" ? "Follow the move…" : "Accept the change"}
                          </button>
                        )}
                        {s.actions.includes("ignore") && (
                          <button type="button" className="btn btn-sm" disabled={busy === key} onClick={() => void shareAction(hub, s, "ignore")}>
                            Ignore
                          </button>
                        )}
                        {s.actions.includes("unignore") && (
                          <button type="button" className="btn btn-sm" disabled={busy === key} onClick={() => void shareAction(hub, s, "unignore")}>
                            Stop ignoring
                          </button>
                        )}
                        {s.actions.includes("remove") && (
                          <button type="button" className="btn btn-sm btn-danger" disabled={busy === key} onClick={() => void shareAction(hub, s, "remove")}>
                            Remove share…
                          </button>
                        )}
                      </div>
                    )}
                  </li>
                );
              })}
            </ul>
          )}

          {hub.files.length > 0 && (
            <>
              <div className="mounts-head" style={{ marginTop: 16 }}>
                Files this hub points to
              </div>
              <ul className="mount-list">
                {hub.files.map((f) => {
                  const key = `${hub.hub_url}|${f.ref}`;
                  return (
                    <li key={f.ref} className={`mount-item ${f.ignored ? "" : "rejected"}`}>
                      <div className="mount-info">
                        <div className="mount-name-row" style={{ flexWrap: "wrap" }}>
                          {f.is_dir ? <Folder size={14} strokeWidth={1.6} /> : <FileText size={14} strokeWidth={1.6} />}
                          <span className="mount-name">{f.label || f.path}</span>
                          <span className="tag-chip mono">{f.ref.startsWith("tag:") ? "Tag" : "Share link"}</span>
                          <span className="reject-badge" title={f.detail || undefined}>
                            {statusLabel(f.status, f.is_dir ? "folder" : "file")} since {when(f.since)}
                          </span>
                          {f.ignored && <span className="tag-chip">Ignored</span>}
                        </div>
                        <div className="mount-path mono">
                          {f.share_name ? `${f.share_name} / ` : ""}
                          {f.path}
                          {f.new_path ? ` → ${f.new_path}` : ""}
                        </div>
                      </div>
                      {f.actions.length > 0 && (
                        <div className="mount-actions">
                          {f.actions.includes("accept") && (
                            <button type="button" className="btn btn-sm" disabled={busy === key} onClick={() => void fileAction(hub, f, "accept")}>
                              {f.status === "moved" ? "Follow the move…" : "Accept the change"}
                            </button>
                          )}
                          {f.actions.includes("ignore") && (
                            <button type="button" className="btn btn-sm" disabled={busy === key} onClick={() => void fileAction(hub, f, "ignore")}>
                              Ignore
                            </button>
                          )}
                          {f.actions.includes("unignore") && (
                            <button type="button" className="btn btn-sm" disabled={busy === key} onClick={() => void fileAction(hub, f, "unignore")}>
                              Stop ignoring
                            </button>
                          )}
                        </div>
                      )}
                    </li>
                  );
                })}
              </ul>
            </>
          )}
        </section>
      ))}

      <section className="card">
        <div className="section-head">
          <h2 className="section-title">Event log</h2>
          {report.log_path && (
            <span className="field-hint mono" title="Kept on this computer only">
              {report.log_path}
            </span>
          )}
        </div>
        {report.events.length === 0 ? (
          <div className="mounts-empty">Nothing has happened yet. Status changes, file checks and what you do here are logged.</div>
        ) : (
          <ul className="health-events">
            {report.events.map((e, i) => (
              <li key={`${e.at}-${i}`}>
                <time className="mono" dateTime={e.at}>
                  {when(e.at)}
                </time>
                <span className="health-event-where">
                  {[hostOf(e.hub), e.name].filter(Boolean).join(" · ") || "This computer"}
                </span>
                <span className={e.kind === "status" && e.to && e.to !== "ok" ? "reject-badge" : undefined}>{eventText(e)}</span>
              </li>
            ))}
          </ul>
        )}
      </section>

      <ModalDialog
        open={relinking !== null}
        title={relinking ? `Relink "${relinking.share.name}"` : "Relink"}
        onClose={() => setRelinking(null)}
      >
        {relinking && (
          <form onSubmit={(e) => void submitRelink(e)} className="section-stack" style={{ gap: 12 }}>
            <div className="field">
              <label htmlFor="relink-path">Where is this {relinking.share.kind === "file" ? "file" : "folder"} on this computer now?</label>
              <div style={{ display: "flex", gap: 8 }}>
                <input
                  id="relink-path"
                  type="text"
                  className="mono"
                  style={{ flex: 1, minWidth: 0 }}
                  value={relinkPath}
                  onChange={(e) => setRelinkPath(e.target.value)}
                  autoFocus
                />
                <button type="button" className="btn" onClick={() => void browseRelink()}>
                  <FolderOpen size={14} strokeWidth={1.6} />
                  <span>Browse…</span>
                </button>
              </div>
              <span className="field-hint">
                It was at <span className="mono">{relinking.share.path}</span>. The new place is approved for {hubName(relinking.hub.hub_url)}, and the
                hub is told about it. Nothing is moved or copied.
              </span>
            </div>
            <div className="modal-actions">
              <button type="button" className="btn" onClick={() => setRelinking(null)}>
                Cancel
              </button>
              <button type="submit" className="btn btn-primary" disabled={!relinkPath.trim()}>
                Relink
              </button>
            </div>
          </form>
        )}
      </ModalDialog>
    </div>
  );
}
