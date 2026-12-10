/**
 * UsersGroupsView — Governance dashboard with Members & recursive Invite Lineage Tree,
 * Invite Key minting/revocation, Groups with Host-Admin-governed download/preview audit toggles,
 * and a filterable Audit Log viewer.
 */
import { FormEvent, useCallback, useEffect, useMemo, useState } from "react";
import {
  Check,
  Copy,
  GitBranch,
  KeyRound,
  Megaphone,
  Plus,
  RefreshCw,
  ScrollText,
  ShieldAlert,
  Trash2,
  UserPlus,
  Users,
} from "lucide-react";
import { Announcement, AnnouncementKind, api, AuditEntry, formatDate, Group, InviteKey, PublicNetworkConfig, User } from "../api";
import { hubOrigin } from "../platform";
import { ModalDialog } from "./ModalDialog";
import { SettingsView } from "./SettingsView";
import { askConfirm } from "./Dialogs";

interface UsersGroupsViewProps {
  currentUser: User;
  netConfig: PublicNetworkConfig | null;
  onSettingsSaved: () => Promise<void>;
  onAnnouncementsChanged?: () => Promise<void>;
}

type PeopleTab = "members" | "invites" | "groups" | "audit" | "broadcasts" | "policy";

export function UsersGroupsView({ currentUser, netConfig, onSettingsSaved, onAnnouncementsChanged }: UsersGroupsViewProps) {
  const isHostAdmin = currentUser.role === "host_admin";
  const isGroupAdmin = currentUser.role === "group_admin";
  const canInvite =
    isHostAdmin ||
    currentUser.can_invite ||
    (isGroupAdmin && Boolean(netConfig?.allow_group_admin_invites));

  const [subTab, setSubTab] = useState<PeopleTab>(isHostAdmin || isGroupAdmin ? "members" : "invites");

  const [users, setUsers] = useState<User[]>([]);
  const [groups, setGroups] = useState<Group[]>([]);
  const [aclNodes, setAclNodes] = useState<{ id: string; display_name: string; is_owner: boolean; mounts: { id: string; name: string }[] }[]>([]);
  const [mountAcls, setMountAcls] = useState<
    {
      id: string;
      node_id: string;
      mount_id: string;
      group_id: string;
      group_name?: string;
      can_read: boolean;
      can_write: boolean;
      can_delete: boolean;
      can_share: boolean;
      can_compute: boolean;
    }[]
  >([]);
  const [aclNodeId, setAclNodeId] = useState("");
  const [aclMountId, setAclMountId] = useState("");
  const [aclGroupId, setAclGroupId] = useState("");
  const [aclRead, setAclRead] = useState(true);
  const [aclWrite, setAclWrite] = useState(false);
  const [aclDelete, setAclDelete] = useState(false);
  const [aclShare, setAclShare] = useState(true);
  const [aclCompute, setAclCompute] = useState(false);
  const [invites, setInvites] = useState<InviteKey[]>([]);
  const [auditEntries, setAuditEntries] = useState<AuditEntry[]>([]);
  const [auditTotal, setAuditTotal] = useState(0);
  const [auditCategory, setAuditCategory] = useState<"all" | "core" | "download" | "preview">("all");
  const [auditActor, setAuditActor] = useState("");
  const [auditGroup, setAuditGroup] = useState("");
  const [auditSearch, setAuditSearch] = useState("");
  const [auditLoading, setAuditLoading] = useState(false);

  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  const [userModalOpen, setUserModalOpen] = useState(false);
  const [newUser, setNewUser] = useState({ email: "", username: "", display_name: "", password: "", role: "member" });

  const [inviteModalOpen, setInviteModalOpen] = useState(false);
  const [newInvite, setNewInvite] = useState({
    role: "member",
    group_id: "",
    max_uses: 1,
    expires_in_hours: 72,
    note: "",
  });
  const [mintedInvite, setMintedInvite] = useState<InviteKey | null>(null);
  const [copiedId, setCopiedId] = useState<string | null>(null);

  const [groupModalOpen, setGroupModalOpen] = useState(false);
  const [newGroup, setNewGroup] = useState({ name: "", description: "" });
  const [memberPick, setMemberPick] = useState<Record<string, string>>({});

  const [announcements, setAnnouncements] = useState<Announcement[]>([]);
  const [newAnn, setNewAnn] = useState<{
    title: string;
    body: string;
    kind: AnnouncementKind;
    dismissible: boolean;
    expires_in_hours: number;
  }>({
    title: "",
    body: "",
    kind: "broadcast",
    dismissible: true,
    expires_in_hours: 0,
  });

  const refreshCore = useCallback(async () => {
    setError(null);
    try {
      const tasks: Promise<void>[] = [];
      if (isHostAdmin || isGroupAdmin) {
        tasks.push(api.listUsers().then((r) => setUsers(r.users)));
        tasks.push(api.listGroups().then((r) => setGroups(r.groups)));
        if (isHostAdmin) {
          tasks.push(api.listNodes().then((r) => setAclNodes(r.nodes)));
          tasks.push(api.listMountACLs().then((r) => setMountAcls(r.acls)));
        }
      }
      if (canInvite) {
        tasks.push(api.listInvites().then((r) => setInvites(r.invites)));
      }
      if (isHostAdmin) {
        tasks.push(api.listAnnouncements(true).then((r) => setAnnouncements(r.announcements)));
      }
      await Promise.all(tasks);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to load people data");
    }
  }, [isHostAdmin, isGroupAdmin, canInvite]);

  const refreshAudit = useCallback(async () => {
    if (!isHostAdmin && !isGroupAdmin) return;
    if (!isHostAdmin && !auditGroup) {
      setAuditEntries([]);
      setAuditTotal(0);
      return;
    }
    setAuditLoading(true);
    setError(null);
    try {
      const res = await api.listAuditLogs({
        category: auditCategory,
        actor_id: auditActor || undefined,
        group_id: auditGroup || undefined,
        search: auditSearch.trim() || undefined,
        limit: 100,
      });
      setAuditEntries(res.entries);
      setAuditTotal(res.total);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to load audit log");
    } finally {
      setAuditLoading(false);
    }
  }, [isHostAdmin, isGroupAdmin, auditCategory, auditActor, auditGroup, auditSearch]);

  useEffect(() => {
    void refreshCore();
  }, [refreshCore]);

  useEffect(() => {
    if (subTab === "audit") {
      void refreshAudit();
    }
  }, [subTab, refreshAudit]);

  // Build recursive invite tree for Host Admin
  const inviteChildren = useMemo(() => {
    const map = new Map<string, User[]>();
    for (const u of users) {
      const parent = u.invited_by || "__root__";
      const list = map.get(parent) ?? [];
      list.push(u);
      map.set(parent, list);
    }
    return map;
  }, [users]);

  function copyText(id: string, text: string) {
    navigator.clipboard?.writeText(text).then(() => {
      setCopiedId(id);
      window.setTimeout(() => setCopiedId((prev) => (prev === id ? null : prev)), 1800);
    });
  }

  async function handleCreateUser(e: FormEvent) {
    e.preventDefault();
    setError(null);
    try {
      await api.createUser({
        email: newUser.email.trim() || undefined,
        username: newUser.username.trim() || undefined,
        display_name: newUser.display_name,
        password: newUser.password,
        role: newUser.role,
      });
      setNewUser({ email: "", username: "", display_name: "", password: "", role: "member" });
      setUserModalOpen(false);
      await refreshCore();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to create user");
    }
  }

  async function handleToggleDisabled(u: User) {
    const next = !u.disabled;
    if (
      next &&
      !(await askConfirm(
        `Disable ${u.display_name}? They're signed out and can't sign in, their machines disconnect, and their public links and invites stop working. Nothing is deleted; you can enable them again.`,
        { title: "Disable member", confirmLabel: "Disable", danger: true },
      ))
    )
      return;
    setError(null);
    try {
      await api.setUserDisabled(u.id, next);
      await refreshCore();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to update the member");
    }
  }

  async function handleDeleteUser(u: User) {
    if (
      !(await askConfirm(
        `Delete ${u.display_name} for good? This removes their account and, with it, their machines and shared folders on this hub, their share links, access rules, tags and group memberships. Files on their computers aren't touched.

To stop them without losing anything, disable them instead.`,
        { title: "Delete member", confirmLabel: "Delete", danger: true },
      ))
    )
      return;
    setError(null);
    try {
      await api.deleteUser(u.id);
      await refreshCore();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to delete user");
    }
  }

  async function handleToggleTrustedInviter(u: User, nextCanInvite: boolean, nextQuota: number) {
    setError(null);
    try {
      await api.updateUserInvitePerms(u.id, { can_invite: nextCanInvite, invite_quota: nextQuota });
      setNotice(`Updated invite permissions for ${u.display_name}.`);
      await refreshCore();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to update invite permissions");
    }
  }

  async function handleCreateInvite(e: FormEvent) {
    e.preventDefault();
    setError(null);
    try {
      const res = await api.createInvite({
        role: isHostAdmin ? newInvite.role : "member",
        group_id: newInvite.group_id || undefined,
        max_uses: Number(newInvite.max_uses) || 1,
        expires_in_hours: Number(newInvite.expires_in_hours) || 0,
        note: newInvite.note,
      });
      setMintedInvite(res.invite);
      setInviteModalOpen(false);
      setNewInvite({ role: "member", group_id: "", max_uses: 1, expires_in_hours: 72, note: "" });
      await refreshCore();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to create invite key");
    }
  }

  async function handleRevokeInvite(k: InviteKey) {
    if (!(await askConfirm(`Revoke invite key ${k.code_prefix}…?`, { title: "Revoke invite", confirmLabel: "Revoke", danger: true }))) return;
    setError(null);
    try {
      await api.revokeInvite(k.id);
      await refreshCore();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to revoke invite key");
    }
  }

  async function handleCreateGroup(e: FormEvent) {
    e.preventDefault();
    setError(null);
    try {
      await api.createGroup(newGroup);
      setNewGroup({ name: "", description: "" });
      setGroupModalOpen(false);
      await refreshCore();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to create group");
    }
  }

  async function handleToggleGroupAudit(g: Group, nextDownloads: boolean, nextPreviews: boolean) {
    setError(null);
    try {
      await api.updateGroupAudit(g.id, { audit_downloads: nextDownloads, audit_previews: nextPreviews });
      setNotice(`Updated audit settings for ${g.name}.`);
      await refreshCore();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to update group audit settings");
    }
  }

  async function handleAddMember(groupId: string) {
    const userId = memberPick[groupId];
    if (!userId) return;
    await api.addGroupMember(groupId, { user_id: userId, role: "member" });
    setMemberPick((prev) => ({ ...prev, [groupId]: "" }));
    await refreshCore();
  }

  async function handleRemoveMember(groupId: string, userId: string) {
    await api.removeGroupMember(groupId, userId);
    await refreshCore();
  }

  async function handleCreateAnnouncement(e: FormEvent) {
    e.preventDefault();
    setError(null);
    try {
      await api.createAnnouncement({
        title: newAnn.title.trim() || undefined,
        body: newAnn.body,
        kind: newAnn.kind,
        dismissible: newAnn.dismissible,
        expires_in_hours: Number(newAnn.expires_in_hours) || 0,
      });
      setNewAnn({ title: "", body: "", kind: "broadcast", dismissible: true, expires_in_hours: 0 });
      setNotice("Sticky broadcast published.");
      await refreshCore();
      if (onAnnouncementsChanged) await onAnnouncementsChanged();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to publish broadcast");
    }
  }

  async function handleDeleteAnnouncement(id: string) {
    setError(null);
    try {
      await api.deleteAnnouncement(id);
      await refreshCore();
      if (onAnnouncementsChanged) await onAnnouncementsChanged();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to remove broadcast");
    }
  }

  function renderTreeBranch(parentId: string, depth: number) {
    const children = inviteChildren.get(parentId) ?? [];
    if (children.length === 0) return null;
    return (
      <div style={{ marginLeft: depth === 0 ? 0 : 20, borderLeft: depth === 0 ? "none" : "1px solid var(--border-hairline)", paddingLeft: depth === 0 ? 0 : 12 }}>
        {children.map((u) => {
          const grandChildren = inviteChildren.get(u.id) ?? [];
          return (
            <div key={u.id} style={{ padding: "6px 0" }}>
              <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap", fontSize: 13, lineHeight: "20px" }}>
                <strong>{u.display_name}</strong>
                {u.username && <span className="mono inline-muted">@{u.username}</span>}
                {u.email && <span className="mono inline-muted">{u.email}</span>}
                <span className="tag-chip mono">{u.role}</span>
                {u.invite_key_prefix && (
                  <span className="tag-chip mono" title="Redeemed invite key">
                    key {u.invite_key_prefix}…
                  </span>
                )}
                {grandChildren.length > 0 && (
                  <span className="inline-muted">· invited {grandChildren.length}</span>
                )}
              </div>
              {renderTreeBranch(u.id, depth + 1)}
            </div>
          );
        })}
      </div>
    );
  }

  const globalDownloadsOn = Boolean(netConfig?.audit_downloads_enabled);
  const globalPreviewsOn = Boolean(netConfig?.audit_previews_enabled);

  return (
    <div className="section-stack">
      {/* Sub-navigation */}
      <div className="segmented" role="tablist" aria-label="People and governance sections" style={{ alignSelf: "flex-start" }}>
        {(isHostAdmin || isGroupAdmin) && (
          <button
            type="button"
            role="tab"
            className="seg-btn"
            aria-pressed={subTab === "members"}
            onClick={() => setSubTab("members")}
          >
            Members &amp; Tree
          </button>
        )}
        {canInvite && (
          <button
            type="button"
            role="tab"
            className="seg-btn"
            aria-pressed={subTab === "invites"}
            onClick={() => setSubTab("invites")}
          >
            Invites ({invites.length})
          </button>
        )}
        {(isHostAdmin || isGroupAdmin) && (
          <button
            type="button"
            role="tab"
            className="seg-btn"
            aria-pressed={subTab === "groups"}
            onClick={() => setSubTab("groups")}
          >
            Groups ({groups.length})
          </button>
        )}
        {(isHostAdmin || isGroupAdmin) && (
          <button
            type="button"
            role="tab"
            className="seg-btn"
            aria-pressed={subTab === "audit"}
            onClick={() => setSubTab("audit")}
          >
            Audit Log
          </button>
        )}
        {isHostAdmin && (
          <button
            type="button"
            role="tab"
            className="seg-btn"
            aria-pressed={subTab === "broadcasts"}
            onClick={() => setSubTab("broadcasts")}
          >
            Broadcasts ({announcements.length})
          </button>
        )}
        {isHostAdmin && (
          <button
            type="button"
            role="tab"
            className="seg-btn"
            aria-pressed={subTab === "policy"}
            onClick={() => setSubTab("policy")}
          >
            Hub Policy &amp; Storage
          </button>
        )}
      </div>

      {notice && (
        <div className="status-banner" role="status">
          <Check size={14} strokeWidth={1.8} />
          <span>{notice}</span>
        </div>
      )}
      {error && (
        <div className="alert-error" role="alert">
          {error}
        </div>
      )}

      {/* Newly minted invite key banner */}
      {mintedInvite && mintedInvite.code && (
        <section className="card" style={{ borderColor: "var(--accent)" }}>
          <div className="section-head">
            <div>
              <h3 className="section-title">
                <KeyRound size={15} strokeWidth={1.6} />
                <span>Invite key created (shown once)</span>
              </h3>
              <p className="page-sub">Share this link or key with the person you are inviting.</p>
            </div>
            <button type="button" className="btn" onClick={() => setMintedInvite(null)}>
              Dismiss
            </button>
          </div>
          <div style={{ display: "flex", gap: 8, flexWrap: "wrap", alignItems: "center", marginTop: 8 }}>
            <code className="tag-chip mono" style={{ fontSize: 13, padding: "6px 10px" }}>
              {mintedInvite.code}
            </code>
            <button
              type="button"
              className="btn btn-primary"
              onClick={() =>
                copyText("minted-url", `${hubOrigin()}/?invite=${encodeURIComponent(mintedInvite.code!)}`)
              }
            >
              {copiedId === "minted-url" ? <Check size={14} /> : <Copy size={14} />}
              <span>{copiedId === "minted-url" ? "Copied link" : "Copy invite link"}</span>
            </button>
            <button
              type="button"
              className="btn"
              onClick={() => copyText("minted-code", mintedInvite.code!)}
            >
              {copiedId === "minted-code" ? <Check size={14} /> : <Copy size={14} />}
              <span>{copiedId === "minted-code" ? "Copied key" : "Copy key"}</span>
            </button>
          </div>
        </section>
      )}

      {/* TAB 1: MEMBERS & INVITE TREE */}
      {subTab === "members" && (isHostAdmin || isGroupAdmin) && (
        <>
          <section className="card">
            <div className="section-head">
              <div>
                <h2 className="section-title">Members</h2>
                <p className="page-sub">
                  Accounts with access to this ourchive hub, their invite lineage, and trusted inviter permissions.
                </p>
              </div>
              <div style={{ display: "flex", gap: 8 }}>
                {canInvite && (
                  <button type="button" className="btn btn-primary" onClick={() => setInviteModalOpen(true)}>
                    <KeyRound size={14} strokeWidth={1.6} />
                    <span>New invite key</span>
                  </button>
                )}
                {isHostAdmin && (
                  <button type="button" className="btn" onClick={() => setUserModalOpen(true)}>
                    <UserPlus size={14} strokeWidth={1.6} />
                    <span>Add directly</span>
                  </button>
                )}
              </div>
            </div>

            <div className="table-wrap">
              <table className="data-table">
                <thead>
                  <tr>
                    <th>Name</th>
                    <th>Identity</th>
                    <th>Role</th>
                    <th>Invited by</th>
                    {isHostAdmin && <th>Trusted inviter</th>}
                    <th className="num-col">Actions</th>
                  </tr>
                </thead>
                <tbody>
                  {users.map((u) => (
                    <tr key={u.id}>
                      <td>
                        {u.display_name}
                        {u.disabled && (
                          <span className="tag-chip" style={{ marginLeft: 6 }}>
                            Disabled
                          </span>
                        )}
                      </td>
                      <td className="mono">
                        {u.username ? `@${u.username}` : ""}
                        {u.username && u.email ? " · " : ""}
                        {u.email || (!u.username ? "—" : "")}
                      </td>
                      <td>
                        <span className="tag-chip mono">{u.role}</span>
                      </td>
                      <td>
                        {u.invited_by_name ? (
                          <span>
                            {u.invited_by_name}
                            {u.invite_key_prefix && (
                              <span className="node-sub mono" style={{ marginLeft: 6 }}>
                                ({u.invite_key_prefix}…)
                              </span>
                            )}
                          </span>
                        ) : (
                          <span className="node-sub">Root</span>
                        )}
                      </td>
                      {isHostAdmin && (
                        <td>
                          {u.role === "host_admin" ? (
                            <span className="node-sub">Always (Host Admin)</span>
                          ) : (
                            <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
                              <input
                                type="checkbox"
                                aria-label={`Allow ${u.display_name} to create invites`}
                                checked={u.can_invite}
                                onChange={(e) => handleToggleTrustedInviter(u, e.target.checked, u.invite_quota)}
                                {...({ switch: "" } as Record<string, string>)}
                              />
                              {u.can_invite && (
                                <input
                                  type="number"
                                  min={0}
                                  title="Invite quota (0 = unlimited)"
                                  aria-label={`Invite quota for ${u.display_name}`}
                                  className="mono"
                                  style={{ width: 64, height: 28, padding: "2px 6px" }}
                                  value={u.invite_quota}
                                  onChange={(e) =>
                                    handleToggleTrustedInviter(u, true, Math.max(0, Number(e.target.value) || 0))
                                  }
                                />
                              )}
                            </div>
                          )}
                        </td>
                      )}
                      <td className="num-col">
                        {isHostAdmin && u.id !== currentUser.id && (
                          <button type="button" className="btn btn-sm" style={{ marginRight: 6 }} onClick={() => void handleToggleDisabled(u)}>
                            {u.disabled ? "Enable" : "Disable"}
                          </button>
                        )}
                        {isHostAdmin && u.id !== currentUser.id && (
                          <button
                            type="button"
                            className="icon-btn danger"
                            aria-label={`Delete ${u.display_name}`}
                            onClick={() => handleDeleteUser(u)}
                          >
                            <Trash2 size={14} strokeWidth={1.5} />
                          </button>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </section>

          {isHostAdmin && (
            <section className="card">
              <div className="section-head">
                <div>
                  <h2 className="section-title">
                    <GitBranch size={15} strokeWidth={1.6} />
                    <span>Invite lineage tree</span>
                  </h2>
                  <p className="page-sub">Every account traced back to the inviter and invite key that brought them in.</p>
                </div>
              </div>
              {renderTreeBranch("__root__", 0)}
            </section>
          )}
        </>
      )}

      {/* TAB 2: INVITE KEYS */}
      {subTab === "invites" && canInvite && (
        <section className="card">
          <div className="section-head">
            <div>
              <h2 className="section-title">Invite keys</h2>
              <p className="page-sub">
                {isHostAdmin
                  ? "All invite keys across the hub, who minted them, and every account that redeemed them."
                  : "Invite keys you have minted for friends."}
              </p>
            </div>
            <button type="button" className="btn btn-primary" onClick={() => setInviteModalOpen(true)}>
              <Plus size={14} strokeWidth={1.6} />
              <span>Generate invite key</span>
            </button>
          </div>

          {invites.length === 0 ? (
            <div className="mounts-empty">
              <KeyRound size={15} strokeWidth={1.5} />
              <span>No invite keys created yet.</span>
            </div>
          ) : (
            <div className="table-wrap">
              <table className="data-table">
                <thead>
                  <tr>
                    <th>Key</th>
                    <th>Created by</th>
                    <th>Role / Group</th>
                    <th>Uses</th>
                    <th>Status</th>
                    <th>Redeemed by</th>
                    <th className="num-col">Actions</th>
                  </tr>
                </thead>
                <tbody>
                  {invites.map((k) => {
                    const exhausted = k.max_uses > 0 && k.use_count >= k.max_uses;
                    const statusLabel = k.revoked
                      ? "Revoked"
                      : k.expired
                        ? "Expired"
                        : exhausted
                          ? "Used"
                          : "Active";
                    return (
                      <tr key={k.id}>
                        <td>
                          <div className="mono">{k.code_prefix}…</div>
                          {k.note && <div className="node-sub">{k.note}</div>}
                        </td>
                        <td>{k.creator_name || "—"}</td>
                        <td>
                          <span className="tag-chip mono">{k.role}</span>
                          {k.group_name && (
                            <span className="tag-chip" style={{ marginLeft: 4 }}>
                              {k.group_name}
                            </span>
                          )}
                        </td>
                        <td className="mono">
                          {k.use_count} / {k.max_uses}
                        </td>
                        <td>
                          <span className="tag-chip mono">{statusLabel}</span>
                          {k.expires_at && !k.revoked && (
                            <div className="node-sub">exp {formatDate(k.expires_at)}</div>
                          )}
                        </td>
                        <td>
                          {k.redeemed_by.length === 0 ? (
                            <span className="node-sub">None yet</span>
                          ) : (
                            <div className="member-chips">
                              {k.redeemed_by.map((ru) => (
                                <span key={ru.id} className="member-chip">
                                  {ru.display_name}
                                  {ru.username ? ` (@${ru.username})` : ""}
                                </span>
                              ))}
                            </div>
                          )}
                        </td>
                        <td className="num-col">
                          {!k.revoked && !exhausted && !k.expired && (
                            <button
                              type="button"
                              className="icon-btn danger"
                              title="Revoke invite key"
                              aria-label={`Revoke ${k.code_prefix}`}
                              onClick={() => handleRevokeInvite(k)}
                            >
                              <Trash2 size={14} strokeWidth={1.5} />
                            </button>
                          )}
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}
        </section>
      )}

      {/* TAB 3: GROUPS & GROUP AUDIT OVERRIDES */}
      {subTab === "groups" && (isHostAdmin || isGroupAdmin) && (
        <section className="card">
          <div className="section-head">
            <div>
              <h2 className="section-title">Groups</h2>
              <p className="page-sub">
                Assign folder permissions, shared GPU access, and optional group-level download/preview audit toggles.
              </p>
            </div>
            {isHostAdmin && (
              <button type="button" className="btn" onClick={() => setGroupModalOpen(true)}>
                <Plus size={15} strokeWidth={1.6} />
                <span>New group</span>
              </button>
            )}
          </div>

          {groups.length === 0 ? (
            <div className="mounts-empty">
              <Users size={16} strokeWidth={1.5} />
              <span>No groups created yet.</span>
            </div>
          ) : (
            <div className="group-list">
              {groups.map((g) => {
                const memberIds = new Set(g.members.map((m) => m.user_id));
                const available = users.filter((u) => !memberIds.has(u.id));
                const canEditAudit =
                  isHostAdmin ||
                  g.members.some((m) => m.user_id === currentUser.id && (m.role === "admin" || isGroupAdmin));

                return (
                  <div key={g.id} className="group-item">
                    <div className="group-head">
                      <div>
                        <strong>{g.name}</strong>
                        {g.description && <div className="node-sub">{g.description}</div>}
                      </div>
                      {isHostAdmin && (
                        <button
                          type="button"
                          className="icon-btn danger"
                          aria-label={`Delete group ${g.name}`}
                          onClick={async () => {
                            await api.deleteGroup(g.id);
                            await refreshCore();
                          }}
                        >
                          <Trash2 size={14} strokeWidth={1.5} />
                        </button>
                      )}
                    </div>

                    <div className="member-chips">
                      {g.members.length === 0 ? (
                        <span className="node-sub">No members yet</span>
                      ) : (
                        g.members.map((m) => (
                          <span key={m.user_id} className="member-chip">
                            {m.display_name}
                            <button
                              type="button"
                              aria-label={`Remove ${m.display_name} from ${g.name}`}
                              onClick={() => handleRemoveMember(g.id, m.user_id)}
                            >
                              ×
                            </button>
                          </span>
                        ))
                      )}
                    </div>

                    {available.length > 0 && (
                      <div className="add-member-row">
                        <select
                          value={memberPick[g.id] ?? ""}
                          aria-label={`Select user to add to ${g.name}`}
                          onChange={(e) => setMemberPick((prev) => ({ ...prev, [g.id]: e.target.value }))}
                        >
                          <option value="">Add member to {g.name}…</option>
                          {available.map((u) => (
                            <option key={u.id} value={u.id}>
                              {u.display_name} ({u.username ? `@${u.username}` : u.email})
                            </option>
                          ))}
                        </select>
                        <button type="button" className="btn" onClick={() => handleAddMember(g.id)}>
                          Add
                        </button>
                      </div>
                    )}

                    {canEditAudit && (
                      <div className="node-controls" style={{ marginTop: 10, paddingTop: 10, borderTop: "1px solid var(--border-hairline)" }}>
                        <label className="switch-row" style={{ opacity: globalDownloadsOn ? 1 : 0.55 }}>
                          <span>
                            <strong>Audit file downloads in {g.name}</strong>
                            <small>
                              {globalDownloadsOn
                                ? "Record downloads for this group"
                                : "Disabled globally by Host Admin (cannot be enabled here)"}
                            </small>
                          </span>
                          <input
                            type="checkbox"
                            disabled={!globalDownloadsOn}
                            checked={globalDownloadsOn && g.audit_downloads}
                            onChange={(e) => handleToggleGroupAudit(g, e.target.checked, g.audit_previews)}
                            {...({ switch: "" } as Record<string, string>)}
                          />
                        </label>

                        <label className="switch-row" style={{ opacity: globalPreviewsOn ? 1 : 0.55 }}>
                          <span>
                            <strong>Audit file previews in {g.name}</strong>
                            <small>
                              {globalPreviewsOn
                                ? "Record previews for this group"
                                : "Disabled globally by Host Admin (cannot be enabled here)"}
                            </small>
                          </span>
                          <input
                            type="checkbox"
                            disabled={!globalPreviewsOn}
                            checked={globalPreviewsOn && g.audit_previews}
                            onChange={(e) => handleToggleGroupAudit(g, g.audit_downloads, e.target.checked)}
                            {...({ switch: "" } as Record<string, string>)}
                          />
                        </label>
                      </div>
                    )}
                  </div>
                );
              })}
            </div>
          )}

          {isHostAdmin && (
            <div style={{ marginTop: 22, paddingTop: 18, borderTop: "1px solid var(--border-hairline)" }}>
              <h3 className="section-title" style={{ marginBottom: 4 }}>
                Per-Folder Group ACLs
              </h3>
              <p className="page-sub" style={{ marginTop: 0 }}>
                Restrict a shared folder to specific groups. Folders with no ACL rules remain readable by all members. Only machine owners can grant Write/Delete on their own machines.
              </p>

              <form
                style={{ display: "flex", flexWrap: "wrap", gap: 8, alignItems: "center", marginBottom: 14 }}
                onSubmit={async (e) => {
                  e.preventDefault();
                  if (!aclNodeId || !aclMountId || !aclGroupId) return;
                  setError(null);
                  try {
                    await api.upsertMountACL({
                      node_id: aclNodeId,
                      mount_id: aclMountId,
                      group_id: aclGroupId,
                      can_read: aclRead,
                      can_write: aclWrite,
                      can_delete: aclDelete,
                      can_share: aclShare,
                      can_compute: aclCompute,
                    });
                    const res = await api.listMountACLs();
                    setMountAcls(res.acls);
                  } catch (err) {
                    setError(err instanceof Error ? err.message : "Failed to save folder ACL");
                  }
                }}
              >
                <select
                  aria-label="Select machine"
                  value={aclNodeId}
                  onChange={(e) => {
                    setAclNodeId(e.target.value);
                    const n = aclNodes.find((x) => x.id === e.target.value);
                    setAclMountId(n?.mounts[0]?.id ?? "");
                  }}
                >
                  <option value="">Select machine…</option>
                  {aclNodes.map((n) => (
                    <option key={n.id} value={n.id}>
                      {n.display_name}
                    </option>
                  ))}
                </select>

                <select
                  aria-label="Select folder"
                  value={aclMountId}
                  onChange={(e) => setAclMountId(e.target.value)}
                >
                  <option value="">Select folder…</option>
                  {(aclNodes.find((n) => n.id === aclNodeId)?.mounts ?? []).map((m) => (
                    <option key={m.id} value={m.id}>
                      {m.name}
                    </option>
                  ))}
                </select>

                <select
                  aria-label="Select group"
                  value={aclGroupId}
                  onChange={(e) => setAclGroupId(e.target.value)}
                >
                  <option value="">Select group…</option>
                  {groups.map((g) => (
                    <option key={g.id} value={g.id}>
                      {g.name}
                    </option>
                  ))}
                </select>

                <label style={{ display: "inline-flex", gap: 4, alignItems: "center", fontSize: 12 }}>
                  <input type="checkbox" checked={aclRead} onChange={(e) => setAclRead(e.target.checked)} /> Read
                </label>
                <label style={{ display: "inline-flex", gap: 4, alignItems: "center", fontSize: 12 }}>
                  <input type="checkbox" checked={aclShare} onChange={(e) => setAclShare(e.target.checked)} /> Share
                </label>
                <label style={{ display: "inline-flex", gap: 4, alignItems: "center", fontSize: 12 }}>
                  <input type="checkbox" checked={aclWrite} onChange={(e) => setAclWrite(e.target.checked)} /> Write
                </label>
                <label style={{ display: "inline-flex", gap: 4, alignItems: "center", fontSize: 12 }}>
                  <input type="checkbox" checked={aclDelete} onChange={(e) => setAclDelete(e.target.checked)} /> Delete
                </label>
                <label style={{ display: "inline-flex", gap: 4, alignItems: "center", fontSize: 12 }}>
                  <input type="checkbox" checked={aclCompute} onChange={(e) => setAclCompute(e.target.checked)} /> Compute
                </label>

                <button type="submit" className="btn btn-primary" disabled={!aclNodeId || !aclMountId || !aclGroupId}>
                  Save rule
                </button>
              </form>

              {mountAcls.length === 0 ? (
                <p className="inline-muted" style={{ margin: 0 }}>
                  No folder ACL rules configured yet (all shared folders use default member visibility).
                </p>
              ) : (
                <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
                  {mountAcls.map((a) => {
                    const node = aclNodes.find((n) => n.id === a.node_id);
                    const mount = node?.mounts.find((m) => m.id === a.mount_id);
                    return (
                      <div
                        key={a.id}
                        style={{
                          display: "flex",
                          justifyContent: "space-between",
                          alignItems: "center",
                          gap: 8,
                          padding: "8px 10px",
                          border: "1px solid var(--border-hairline)",
                          borderRadius: 8,
                        }}
                      >
                        <div>
                          <strong>{node?.display_name ?? a.node_id}</strong> / <span className="mono">{mount?.name ?? a.mount_id}</span>{" "}
                          <span className="tag-chip">{a.group_name ?? a.group_id}</span>
                          <span className="inline-muted mono" style={{ marginLeft: 8, fontSize: 11 }}>
                            {[
                              a.can_read && "read",
                              a.can_share && "share",
                              a.can_write && "write",
                              a.can_delete && "delete",
                              a.can_compute && "compute",
                            ]
                              .filter(Boolean)
                              .join(", ")}
                          </span>
                        </div>
                        <button
                          type="button"
                          className="btn btn-danger btn-sm"
                          onClick={async () => {
                            await api.deleteMountACL(a.id, a.node_id);
                            const res = await api.listMountACLs();
                            setMountAcls(res.acls);
                          }}
                        >
                          Remove
                        </button>
                      </div>
                    );
                  })}
                </div>
              )}
            </div>
          )}
        </section>
      )}

      {/* TAB 4: AUDIT LOG */}
      {subTab === "audit" && (isHostAdmin || isGroupAdmin) && (
        <section className="card">
          <div className="section-head">
            <div>
              <h2 className="section-title">
                <ScrollText size={16} strokeWidth={1.6} />
                <span>Audit log</span>
              </h2>
              <p className="page-sub">
                Differentiated activity trail ({auditTotal} matching events). Configure active tiers in Settings.
              </p>
            </div>
            <button type="button" className="btn" onClick={() => void refreshAudit()} disabled={auditLoading}>
              <RefreshCw size={14} strokeWidth={1.6} />
              <span>Refresh</span>
            </button>
          </div>

          <div style={{ display: "flex", gap: 8, flexWrap: "wrap", marginBottom: 14 }}>
            <select
              aria-label="Filter audit category"
              value={auditCategory}
              onChange={(e) => setAuditCategory(e.target.value as "all" | "core" | "download" | "preview")}
            >
              <option value="all">All categories</option>
              <option value="core">Core activity (auth, invites, uploads, admin)</option>
              <option value="download">File downloads</option>
              <option value="preview">File previews</option>
            </select>

            {isHostAdmin && (
              <select aria-label="Filter by user" value={auditActor} onChange={(e) => setAuditActor(e.target.value)}>
                <option value="">All users</option>
                {users.map((u) => (
                  <option key={u.id} value={u.id}>
                    {u.display_name} ({u.username ? `@${u.username}` : u.email})
                  </option>
                ))}
              </select>
            )}

            <select aria-label="Filter by group" value={auditGroup} onChange={(e) => setAuditGroup(e.target.value)}>
              <option value="">{isHostAdmin ? "All groups" : "Select a group you admin…"}</option>
              {groups.map((g) => (
                <option key={g.id} value={g.id}>
                  {g.name}
                </option>
              ))}
            </select>

            <input
              type="search"
              placeholder="Search action, target, IP…"
              value={auditSearch}
              onChange={(e) => setAuditSearch(e.target.value)}
              style={{ flex: "1 1 180px" }}
            />
          </div>

          {!isHostAdmin && !auditGroup ? (
            <div className="mounts-empty">
              <ShieldAlert size={15} strokeWidth={1.6} />
              <span>Select one of your groups above to inspect its audit trail.</span>
            </div>
          ) : auditEntries.length === 0 ? (
            <div className="mounts-empty">No audit events recorded for this filter.</div>
          ) : (
            <div className="table-wrap">
              <table className="data-table">
                <thead>
                  <tr>
                    <th>Time</th>
                    <th>Tier</th>
                    <th>Actor</th>
                    <th>Action</th>
                    <th>Target / Details</th>
                    <th>IP</th>
                  </tr>
                </thead>
                <tbody>
                  {auditEntries.map((ev) => (
                    <tr key={ev.id}>
                      <td className="mono" style={{ whiteSpace: "nowrap", fontSize: 12 }}>
                        {new Date(ev.created_at).toLocaleString()}
                      </td>
                      <td>
                        <span
                          className="tag-chip mono"
                          style={
                            ev.category === "download"
                              ? { borderColor: "var(--ok)", color: "var(--ok)" }
                              : ev.category === "preview"
                                ? { borderColor: "var(--io-up)", color: "var(--io-up)" }
                                : undefined
                          }
                        >
                          {ev.category}
                        </span>
                      </td>
                      <td>{ev.actor_label || "—"}</td>
                      <td className="mono">{ev.action}</td>
                      <td className="mono" style={{ fontSize: 12, maxWidth: 280, overflow: "hidden", textOverflow: "ellipsis" }}>
                        {ev.target_id || (ev.metadata ? JSON.stringify(ev.metadata) : "—")}
                      </td>
                      <td className="mono" style={{ fontSize: 12 }}>
                        {ev.ip_address || "—"}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </section>
      )}

      {/* TAB 5: STICKY BROADCASTS (HOST ADMIN) */}
      {subTab === "broadcasts" && isHostAdmin && (
        <div className="section-stack">
          <section className="card">
            <div className="section-head">
              <div>
                <h2 className="section-title">
                  <Megaphone size={16} strokeWidth={1.6} />
                  <span>Publish sticky message</span>
                </h2>
                <p className="page-sub">
                  Pin an announcement, maintenance notice, warning, or error banner at the top of every member's
                  screen.
                </p>
              </div>
            </div>

            <form className="form-stack" onSubmit={handleCreateAnnouncement}>
              <div className="settings-grid-2">
                <div className="field">
                  <label htmlFor="ann-kind">Style / severity</label>
                  <select
                    id="ann-kind"
                    value={newAnn.kind}
                    onChange={(e) => setNewAnn((p) => ({ ...p, kind: e.target.value as AnnouncementKind }))}
                  >
                    <option value="broadcast">Admin broadcast (accent)</option>
                    <option value="notice">Notification (neutral)</option>
                    <option value="warning">Warning (amber)</option>
                    <option value="error">Error / outage (red)</option>
                  </select>
                </div>

                <div className="field">
                  <label htmlFor="ann-exp">Auto-expire in (hours, 0 = manual)</label>
                  <input
                    id="ann-exp"
                    type="number"
                    min={0}
                    className="mono"
                    value={newAnn.expires_in_hours}
                    onChange={(e) =>
                      setNewAnn((p) => ({ ...p, expires_in_hours: Math.max(0, Number(e.target.value) || 0) }))
                    }
                  />
                </div>
              </div>

              <div className="field">
                <label htmlFor="ann-title">Title (optional)</label>
                <input
                  id="ann-title"
                  type="text"
                  placeholder="e.g. Scheduled server maintenance"
                  value={newAnn.title}
                  onChange={(e) => setNewAnn((p) => ({ ...p, title: e.target.value }))}
                />
              </div>

              <div className="field">
                <label htmlFor="ann-body">Message</label>
                <input
                  id="ann-body"
                  type="text"
                  required
                  placeholder="e.g. Hub will restart at 2:00 AM EST for updates."
                  value={newAnn.body}
                  onChange={(e) => setNewAnn((p) => ({ ...p, body: e.target.value }))}
                />
              </div>

              <div className="node-controls" style={{ gridTemplateColumns: "1fr" }}>
                <label className="switch-row">
                  <span>
                    <strong>Allow members to dismiss</strong>
                    <small>Turn off for critical messages that must stay pinned until you clear them</small>
                  </span>
                  <input
                    type="checkbox"
                    checked={newAnn.dismissible}
                    onChange={(e) => setNewAnn((p) => ({ ...p, dismissible: e.target.checked }))}
                    {...({ switch: "" } as Record<string, string>)}
                  />
                </label>
              </div>

              <div className="modal-actions">
                <button type="submit" className="btn btn-primary">
                  <Megaphone size={14} strokeWidth={1.6} />
                  <span>Publish sticky message</span>
                </button>
              </div>
            </form>
          </section>

          <section className="card">
            <div className="section-head">
              <div>
                <h2 className="section-title">Active sticky messages</h2>
                <p className="page-sub">Clear a broadcast anytime to remove it from all connected clients.</p>
              </div>
              {announcements.length > 0 && (
                <button
                  type="button"
                  className="btn btn-danger"
                  onClick={async () => {
                    for (const a of announcements) {
                      await api.deleteAnnouncement(a.id);
                    }
                    await refreshCore();
                    if (onAnnouncementsChanged) await onAnnouncementsChanged();
                  }}
                >
                  <Trash2 size={14} strokeWidth={1.6} />
                  <span>Clear all</span>
                </button>
              )}
            </div>
            {announcements.length === 0 ? (
              <div className="mounts-empty">
                <Megaphone size={15} strokeWidth={1.5} />
                <span>No sticky messages published.</span>
              </div>
            ) : (
              <div className="table-wrap">
                <table className="data-table">
                  <thead>
                    <tr>
                      <th>Style</th>
                      <th>Message</th>
                      <th>Dismissible</th>
                      <th>Expires</th>
                      <th className="num-col">Actions</th>
                    </tr>
                  </thead>
                  <tbody>
                    {announcements.map((a) => (
                      <tr key={a.id}>
                        <td>
                          <span className="tag-chip mono">{a.kind}</span>
                        </td>
                        <td>
                          {a.title && <strong style={{ marginRight: 6 }}>{a.title}</strong>}
                          <span>{a.body}</span>
                        </td>
                        <td className="mono">{a.dismissible ? "Yes" : "Pinned"}</td>
                        <td className="mono">{a.expires_at ? formatDate(a.expires_at) : "Manual"}</td>
                        <td className="num-col">
                          <button
                            type="button"
                            className="icon-btn danger"
                            aria-label="Delete broadcast"
                            onClick={() => handleDeleteAnnouncement(a.id)}
                          >
                            <Trash2 size={14} strokeWidth={1.5} />
                          </button>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </section>
        </div>
      )}

      {/* TAB 6: HOST ADMIN POLICY & STORAGE */}
      {subTab === "policy" && isHostAdmin && (
        <SettingsView
          currentUser={currentUser}
          netConfig={netConfig}
          onSettingsSaved={onSettingsSaved}
          embeddedInAdmin
        />
      )}

      {/* MODAL: GENERATE INVITE KEY */}
      <ModalDialog open={inviteModalOpen} title="Generate invite key" onClose={() => setInviteModalOpen(false)}>
        <form className="form-stack" onSubmit={handleCreateInvite}>
          {isHostAdmin && (
            <div className="field">
              <label htmlFor="inv-role">Assigned role</label>
              <select
                id="inv-role"
                value={newInvite.role}
                onChange={(e) => setNewInvite((p) => ({ ...p, role: e.target.value }))}
              >
                <option value="member">Member</option>
                <option value="group_admin">Group Admin</option>
                <option value="host_admin">Host Admin</option>
              </select>
            </div>
          )}

          {groups.length > 0 && (
            <div className="field">
              <label htmlFor="inv-group">Auto-add to group (optional)</label>
              <select
                id="inv-group"
                value={newInvite.group_id}
                onChange={(e) => setNewInvite((p) => ({ ...p, group_id: e.target.value }))}
              >
                <option value="">None</option>
                {groups.map((g) => (
                  <option key={g.id} value={g.id}>
                    {g.name}
                  </option>
                ))}
              </select>
            </div>
          )}

          <div className="settings-grid-2">
            <div className="field">
              <label htmlFor="inv-uses">Max uses</label>
              <input
                id="inv-uses"
                type="number"
                min={1}
                max={isHostAdmin ? 100 : 5}
                className="mono"
                value={newInvite.max_uses}
                onChange={(e) => setNewInvite((p) => ({ ...p, max_uses: Math.max(1, Number(e.target.value) || 1) }))}
              />
            </div>

            <div className="field">
              <label htmlFor="inv-exp">Expires in (hours, 0 = never)</label>
              <input
                id="inv-exp"
                type="number"
                min={0}
                className="mono"
                value={newInvite.expires_in_hours}
                onChange={(e) =>
                  setNewInvite((p) => ({ ...p, expires_in_hours: Math.max(0, Number(e.target.value) || 0) }))
                }
              />
            </div>
          </div>

          <div className="field">
            <label htmlFor="inv-note">Note (optional)</label>
            <input
              id="inv-note"
              type="text"
              placeholder="e.g. For Alex"
              value={newInvite.note}
              onChange={(e) => setNewInvite((p) => ({ ...p, note: e.target.value }))}
            />
          </div>

          <div className="modal-actions">
            <button type="button" className="btn" onClick={() => setInviteModalOpen(false)}>
              Cancel
            </button>
            <button type="submit" className="btn btn-primary">
              Create invite key
            </button>
          </div>
        </form>
      </ModalDialog>

      {/* MODAL: ADD MEMBER DIRECTLY (HOST ADMIN) */}
      <ModalDialog open={userModalOpen} title="Add member directly" onClose={() => setUserModalOpen(false)}>
        <form className="form-stack" onSubmit={handleCreateUser}>
          <div className="field">
            <label htmlFor="new-user-name">Display name</label>
            <input
              id="new-user-name"
              type="text"
              autoComplete="name"
              required
              value={newUser.display_name}
              onChange={(e) => setNewUser((p) => ({ ...p, display_name: e.target.value }))}
            />
          </div>
          <div className="field">
            <label htmlFor="new-user-username">Username</label>
            <input
              id="new-user-username"
              type="text"
              autoComplete="off"
              spellCheck={false}
              value={newUser.username}
              onChange={(e) => setNewUser((p) => ({ ...p, username: e.target.value }))}
              placeholder="Optional depending on hub policy"
            />
          </div>
          <div className="field">
            <label htmlFor="new-user-email">Email</label>
            <input
              id="new-user-email"
              type="email"
              autoComplete="off"
              spellCheck={false}
              value={newUser.email}
              onChange={(e) => setNewUser((p) => ({ ...p, email: e.target.value }))}
              placeholder="Optional depending on hub policy"
            />
          </div>
          <div className="field">
            <label htmlFor="new-user-pass">Temporary password</label>
            <span className="field-hint">At least 8 characters.</span>
            <input
              id="new-user-pass"
              type="password"
              autoComplete="new-password"
              required
              minLength={8}
              value={newUser.password}
              onChange={(e) => setNewUser((p) => ({ ...p, password: e.target.value }))}
            />
          </div>
          <div className="field">
            <label htmlFor="new-user-role">Role</label>
            <select
              id="new-user-role"
              value={newUser.role}
              onChange={(e) => setNewUser((p) => ({ ...p, role: e.target.value }))}
            >
              <option value="member">Member</option>
              <option value="group_admin">Group Admin</option>
              <option value="host_admin">Host Admin</option>
            </select>
          </div>
          <div className="modal-actions">
            <button type="button" className="btn" onClick={() => setUserModalOpen(false)}>
              Cancel
            </button>
            <button type="submit" className="btn btn-primary">
              Create account
            </button>
          </div>
        </form>
      </ModalDialog>

      {/* MODAL: CREATE GROUP */}
      <ModalDialog open={groupModalOpen} title="Create group" onClose={() => setGroupModalOpen(false)}>
        <form className="form-stack" onSubmit={handleCreateGroup}>
          <div className="field">
            <label htmlFor="new-group-name">Group name</label>
            <input
              id="new-group-name"
              type="text"
              required
              value={newGroup.name}
              onChange={(e) => setNewGroup((p) => ({ ...p, name: e.target.value }))}
              placeholder="e.g. Friends"
            />
          </div>
          <div className="field">
            <label htmlFor="new-group-desc">Description</label>
            <input
              id="new-group-desc"
              type="text"
              value={newGroup.description}
              onChange={(e) => setNewGroup((p) => ({ ...p, description: e.target.value }))}
              placeholder="Optional note"
            />
          </div>
          <div className="modal-actions">
            <button type="button" className="btn" onClick={() => setGroupModalOpen(false)}>
              Cancel
            </button>
            <button type="submit" className="btn btn-primary">
              Create group
            </button>
          </div>
        </form>
      </ModalDialog>
    </div>
  );
}
