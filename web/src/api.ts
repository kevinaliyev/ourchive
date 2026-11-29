export interface HealthPayload {
  status: string;
  version: string;
  hub_name?: string;
  share_host: string;
  time: string;
}

export type AuthIdentityMode = "email_or_username" | "email_only" | "username_only" | "both";

export interface User {
  id: string;
  email: string;
  username?: string;
  display_name: string;
  role: "host_admin" | "group_admin" | "member";
  invited_by?: string;
  invited_by_name?: string;
  invite_key_id?: string;
  invite_key_prefix?: string;
  can_invite: boolean;
  invite_quota: number;
  created_at: string;
  /** Admin listings only: a Host Admin disabled this member. */
  disabled?: boolean;
}

export interface AuthStatus {
  initialized: boolean;
  auth_identity_mode?: AuthIdentityMode;
  user: User | null;
}

export interface InvitedUser {
  id: string;
  display_name: string;
  username?: string;
  email?: string;
  created_at: string;
}

export interface InviteKey {
  id: string;
  code_prefix: string;
  code?: string;
  created_by: string;
  creator_name: string;
  role: string;
  group_id?: string;
  group_name?: string;
  max_uses: number;
  use_count: number;
  note: string;
  expires_at?: string;
  revoked_at?: string;
  expired: boolean;
  revoked: boolean;
  created_at: string;
  redeemed_by: InvitedUser[];
}

export interface AuditEntry {
  id: string;
  created_at: string;
  category: "core" | "download" | "preview";
  action: string;
  actor_id?: string;
  actor_label: string;
  group_id?: string;
  target_type?: string;
  target_id?: string;
  metadata?: Record<string, unknown>;
  ip_address?: string;
}

export interface GroupMember {
  user_id: string;
  email: string;
  username?: string;
  display_name: string;
  role: "admin" | "member";
}

export interface Group {
  id: string;
  name: string;
  description: string;
  audit_downloads: boolean;
  audit_previews: boolean;
  created_at: string;
  members: GroupMember[];
}

export interface MemberSummary {
  id: string;
  display_name: string;
  username?: string;
}

export type ShareAccessLevel = "none" | "view" | "download" | "all";

export interface ShareUserRule {
  id: string;
  node_id: string;
  mount_id: string;
  user_id: string;
  display_name?: string;
  username?: string;
  access: ShareAccessLevel;
  created_at: string;
}

export interface FolderMount {
  id: string;
  name: string;
  local_path: string;
  kind?: "folder" | "file";
  visibility?: "inherit" | "open" | "private";
  access?: "all" | "view" | "download";
  enabled: boolean;
  allow_sync?: boolean;
  total_bytes?: number;
  rejected?: boolean;
  reject_msg?: string;
  /** The hosting machine refuses this share until its owner approves the folder there. */
  needs_approval?: boolean;
  /** Host health of the mount root, as the hosting machine last reported it. */
  health?: "ok" | "unavailable" | "missing" | "replaced" | "moved" | "changed";
  health_detail?: string;
  /** When the hub saw the status change (RFC 3339). */
  health_since?: string;
}

/** What the hub knows about a member's app identity (GET /api/auth/identity). */
export interface AccountIdentity {
  keys: { id: string; fingerprint: string; created_at: string; revoked_at?: string }[];
  devices: { id: string; name: string; kind: string; fingerprint: string; in_roster: boolean; last_seen_at?: string; revoked_at?: string }[];
}

export interface UsageReport {
  today_up_bytes: number;
  today_down_bytes: number;
  month_up_bytes: number;
  month_down_bytes: number;
}

/** Short labels for a mount's host-health status (design §11). */
export const mountHealthLabel: Record<string, string> = {
  unavailable: "Drive unavailable",
  missing: "Folder missing",
  replaced: "Different folder",
  moved: "Moved",
  changed: "Changed",
};

export interface SyncSubscription {
  id: string;
  source_node_id: string;
  source_node_name: string;
  source_mount_id: string;
  source_mount_name: string;
  contributor_ok: boolean;
  target_node_id: string;
  target_node_name: string;
  target_path: string;
  enabled: boolean;
  created_at: string;
}

export interface ComputeCapabilities {
  enabled: boolean;
  ffmpeg_path?: string;
  cpu_model?: string;
  gpu_model?: string;
  gpu_models?: string[];
  hw_encoders?: string[];
  cpu_cores: number;
  max_concurrent: number;
  active_jobs: number;
}

export interface TrafficStats {
  upload_bps: number;
  download_bps: number;
  upload_cap_mbps: number;
}

export interface NodeView {
  id: string;
  owner_id: string;
  owner_name: string;
  is_owner: boolean;
  display_name: string;
  os: string;
  arch: string;
  status: "online" | "offline" | "paused";
  paused: boolean;
  visibility?: "open" | "private";
  upload_cap_mbps: number;
  allow_group_compute: boolean;
  compute: ComputeCapabilities;
  traffic: TrafficStats;
  /** Bytes this machine moved for this hub, as it last reported (phase 7). */
  usage?: UsageReport;
  mounts: FolderMount[];
  last_seen_at?: string;
  created_at: string;
}

/** One desktop-app installer the hub can offer. `url` may be a path on this hub or an absolute URL. */
export interface ClientDownloadAsset {
  os: "windows" | "macos" | "linux";
  arch: string;
  label: string;
  filename: string;
  url: string;
  size?: number;
}

export interface ClientDownloadInfo {
  /** Where the installers come from: a published release, files on this hub, or nowhere yet. */
  source: "release" | "hub" | "none";
  version?: string;
  release_url?: string;
  assets: ClientDownloadAsset[];
}

export interface EnrollTokenResponse {
  token: string;
  expires_at: string;
  command: string;
  install_windows?: string;
  install_unix?: string;
  download_base_url?: string;
  manifest_url?: string;
  binary_source?: "hub" | "official";
  /** Set when the token reconnects an existing machine. Older hubs never send it. */
  replaces?: { id: string; display_name: string } | null;
}

export interface FileEntry {
  name: string;
  path: string;
  is_dir: boolean;
  size: number;
  mod_time: string;
  mime_type: string;
  tags?: string[];
}

export interface ListResponse {
  path: string;
  entries: FileEntry[];
}

export interface TagSummary {
  id: string;
  slug: string;
  description: string;
  item_count: number;
  created_at: string;
}

export interface TreeItem {
  id: string;
  tag_id: string;
  tag_slug: string;
  node_id: string;
  node_name: string;
  node_status: "online" | "offline" | "paused";
  traffic: TrafficStats;
  mount_id: string;
  mount_name: string;
  rel_path: string;
  is_dir: boolean;
  created_at: string;
}

export interface ShareLink {
  slug: string;
  node_id: string;
  node_name: string;
  node_status: "online" | "offline" | "paused";
  mount_id: string;
  mount_name: string;
  rel_path: string;
  is_dir: boolean;
  title: string;
  mime_type: string;
  size_bytes: number;
  has_password: boolean;
  max_views?: number;
  view_count: number;
  expires_at?: string;
  expired: boolean;
  created_by: string;
  created_at: string;
  url: string;
}

export interface EdgeStorageConfig {
  enabled: boolean;
  provider: "none" | "s3" | "bunny";
  endpoint: string;
  bucket: string;
  region: string;
  public_base_url: string;
  access_key: string;
  secret_key?: string;
  has_secret_key: boolean;
  max_cache_mb: number;
  ttl_hours: number;
}

export interface OIDCProviderConfig {
  id: string;
  name: string;
  enabled: boolean;
  issuer_url: string;
  client_id: string;
  client_secret?: string;
  has_client_secret: boolean;
  scopes: string;
}

export interface HubSettings {
  p2p_enabled: boolean;
  stun_servers: string[];
  allow_relay_fallback: boolean;
  allow_share_relay: boolean;
  max_relay_file_mb: number;
  relay_cap_mbps: number;
  edge_storage: EdgeStorageConfig;
  oidc_providers?: OIDCProviderConfig[];
  auth_identity_mode: AuthIdentityMode;
  allow_group_admin_invites: boolean;
  audit_core_enabled: boolean;
  audit_downloads_enabled: boolean;
  audit_previews_enabled: boolean;
  dev_console_enabled: boolean;
}

export interface PublicNetworkConfig {
  p2p_enabled: boolean;
  stun_servers: string[];
  allow_relay_fallback: boolean;
  allow_share_relay: boolean;
  max_relay_file_mb: number;
  edge_storage_active: boolean;
  edge_provider: string;
  auth_identity_mode: AuthIdentityMode;
  allow_group_admin_invites: boolean;
  audit_core_enabled: boolean;
  audit_downloads_enabled: boolean;
  audit_previews_enabled: boolean;
  dev_console_enabled: boolean;
}

export type AnnouncementKind = "broadcast" | "notice" | "warning" | "error";

export interface Announcement {
  id: string;
  title: string;
  body: string;
  kind: AnnouncementKind;
  dismissible: boolean;
  expires_at?: string;
  created_by: string;
  creator_name: string;
  created_at: string;
}

export interface ComputeJob {
  id: string;
  target_node_id: string;
  node_name: string;
  output_format: string;
  preset: string;
  status: string;
  error_message?: string;
  created_at: string;
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(path, {
    credentials: "same-origin",
    headers: {
      "Content-Type": "application/json",
      ...(init?.headers ?? {}),
    },
    ...init,
  });
  const text = await res.text();
  const data = text ? JSON.parse(text) : {};
  if (!res.ok) {
    throw new Error(data.error || `Request failed (${res.status})`);
  }
  return data as T;
}

export const api = {
  health: () => request<HealthPayload>("/api/health"),
  authStatus: () => request<AuthStatus>("/api/auth/status"),
  setupAdmin: (body: { email: string; username?: string; display_name: string; password: string; setup_code?: string }) =>
    request<{ user: User }>("/api/auth/setup", { method: "POST", body: JSON.stringify(body) }),
  login: (body: { identifier: string; password: string }) =>
    request<{ user: User }>("/api/auth/login", { method: "POST", body: JSON.stringify(body) }),
  /** Where to download the desktop app (newest published client release, or installers on this hub). */
  getClientDownload: () => request<ClientDownloadInfo>("/api/client/download"),
  /** Desktop-app browser sign-in: returns the ourchive:// link that hands a one-time code to the app. */
  authorizeClient: (challenge: string, state: string) =>
    request<{ redirect_url: string }>("/api/auth/client/authorize", {
      method: "POST",
      body: JSON.stringify({ challenge, state }),
    }),
  registerWithInvite: (body: {
    invite_code: string;
    email?: string;
    username?: string;
    display_name: string;
    password: string;
  }) => request<{ user: User }>("/api/auth/register", { method: "POST", body: JSON.stringify(body) }),
  logout: () => request<{ ok: boolean }>("/api/auth/logout", { method: "POST" }),
  logoutAll: () => request<{ ok: boolean }>("/api/auth/logout-all", { method: "POST" }),
  changePassword: (body: { current_password: string; new_password: string }) =>
    request<{ ok: boolean }>("/api/auth/change-password", { method: "POST", body: JSON.stringify(body) }),

  listUsers: () => request<{ users: User[] }>("/api/users"),
  createUser: (body: { email?: string; username?: string; display_name: string; password: string; role: string }) =>
    request<{ user: User }>("/api/users", { method: "POST", body: JSON.stringify(body) }),
  updateUserInvitePerms: (id: string, body: { can_invite: boolean; invite_quota: number }) =>
    request<{ ok: boolean }>(`/api/users/${id}/invite-permissions`, { method: "PATCH", body: JSON.stringify(body) }),
  deleteUser: (id: string) => request<{ ok: boolean }>(`/api/users/${id}`, { method: "DELETE" }),
  setUserDisabled: (id: string, disabled: boolean) =>
    request<{ ok: boolean }>(`/api/users/${id}/${disabled ? "disable" : "enable"}`, { method: "POST" }),

  listInvites: () => request<{ invites: InviteKey[] }>("/api/invites"),
  createInvite: (body: {
    role?: string;
    group_id?: string;
    max_uses?: number;
    expires_in_hours?: number;
    note?: string;
  }) => request<{ invite: InviteKey }>("/api/invites", { method: "POST", body: JSON.stringify(body) }),
  revokeInvite: (id: string) => request<{ ok: boolean }>(`/api/invites/${id}`, { method: "DELETE" }),

  listGroups: () => request<{ groups: Group[] }>("/api/groups"),
  createGroup: (body: { name: string; description: string }) =>
    request<{ group: Group }>("/api/groups", { method: "POST", body: JSON.stringify(body) }),
  updateGroupAudit: (groupId: string, body: { audit_downloads: boolean; audit_previews: boolean }) =>
    request<{ ok: boolean }>(`/api/groups/${groupId}/audit`, { method: "PATCH", body: JSON.stringify(body) }),
  deleteGroup: (id: string) => request<{ ok: boolean }>(`/api/groups/${id}`, { method: "DELETE" }),
  addGroupMember: (groupId: string, body: { user_id: string; role: string }) =>
    request<{ ok: boolean }>(`/api/groups/${groupId}/members`, { method: "POST", body: JSON.stringify(body) }),
  removeGroupMember: (groupId: string, userId: string) =>
    request<{ ok: boolean }>(`/api/groups/${groupId}/members/${userId}`, { method: "DELETE" }),

  listAuditLogs: (params: {
    category?: string;
    actor_id?: string;
    group_id?: string;
    search?: string;
    limit?: number;
    offset?: number;
  }) => {
    const q = new URLSearchParams();
    if (params.category && params.category !== "all") q.set("category", params.category);
    if (params.actor_id) q.set("actor_id", params.actor_id);
    if (params.group_id) q.set("group_id", params.group_id);
    if (params.search) q.set("search", params.search);
    if (params.limit) q.set("limit", String(params.limit));
    if (params.offset) q.set("offset", String(params.offset));
    return request<{ entries: AuditEntry[]; total: number }>(`/api/audit-logs?${q.toString()}`);
  },

  listNodes: () => request<{ nodes: NodeView[] }>("/api/nodes"),
  /** Only the signed-in member's own machines (never another account's). */
  myHosts: () => request<{ hosts: { node_id: string; display_name: string; status: string }[] }>("/api/me/hosts/usage"),
  /** `replaceNodeId` reconnects one of your machines with a new key instead of adding one. */
  createEnrollToken: (displayName: string, replaceNodeId?: string) =>
    request<EnrollTokenResponse>("/api/nodes/enroll-token", {
      method: "POST",
      body: JSON.stringify(
        replaceNodeId ? { display_name: displayName, replace_node_id: replaceNodeId } : { display_name: displayName },
      ),
    }),
  updateNodeConfig: (
    nodeId: string,
    body: {
      display_name?: string;
      paused?: boolean;
      visibility?: "open" | "private";
      upload_cap_mbps?: number;
      allow_group_compute?: boolean;
    },
  ) => request<{ ok: boolean }>(`/api/nodes/${nodeId}/config`, { method: "PATCH", body: JSON.stringify(body) }),
  deleteNode: (nodeId: string) => request<{ ok: boolean }>(`/api/nodes/${nodeId}`, { method: "DELETE" }),

  addMount: (nodeId: string, body: { name: string; local_path: string; kind?: "folder" | "file" }) =>
    request<{ mount: FolderMount }>(`/api/nodes/${nodeId}/mounts`, { method: "POST", body: JSON.stringify(body) }),
  updateMount: (
    nodeId: string,
    mountId: string,
    body: { name?: string; enabled?: boolean; allow_sync?: boolean; visibility?: "inherit" | "open" | "private" },
  ) =>
    request<{ ok: boolean }>(`/api/nodes/${nodeId}/mounts/${mountId}`, {
      method: "PATCH",
      body: JSON.stringify(body),
    }),
  deleteMount: (nodeId: string, mountId: string) =>
    request<{ ok: boolean }>(`/api/nodes/${nodeId}/mounts/${mountId}`, { method: "DELETE" }),
  pickFolder: (nodeId: string) =>
    request<{ path?: string; name?: string; kind?: "folder"; cancelled?: boolean }>(`/api/nodes/${nodeId}/pick-folder`, {
      method: "POST",
    }),
  pickFile: (nodeId: string) =>
    request<{ path?: string; name?: string; kind?: "file"; cancelled?: boolean }>(`/api/nodes/${nodeId}/pick-file`, {
      method: "POST",
    }),

  listFiles: (nodeId: string, mountId: string, relPath = "") => {
    const q = new URLSearchParams({ path: relPath });
    return request<ListResponse>(`/api/vfs/nodes/${nodeId}/mounts/${mountId}/list?${q.toString()}`);
  },
  fileUrl: (nodeId: string, mountId: string, relPath: string, download = false) => {
    const q = new URLSearchParams({ path: relPath });
    if (download) q.set("download", "1");
    return `/api/vfs/nodes/${nodeId}/mounts/${mountId}/file?${q.toString()}`;
  },
  thumbUrl: (nodeId: string, mountId: string, relPath: string) => {
    const q = new URLSearchParams({ path: relPath });
    return `/api/vfs/nodes/${nodeId}/mounts/${mountId}/thumb?${q.toString()}`;
  },
  uploadFile: async (nodeId: string, mountId: string, relPath: string, file: File) => {
    const q = new URLSearchParams({ path: relPath });
    const res = await fetch(`/api/vfs/nodes/${nodeId}/mounts/${mountId}/file?${q.toString()}`, {
      method: "PUT",
      credentials: "same-origin",
      body: file,
    });
    if (!res.ok) {
      const text = await res.text();
      let msg = `Upload failed (${res.status})`;
      try {
        msg = JSON.parse(text).error || msg;
      } catch {}
      throw new Error(msg);
    }
    return res.json();
  },
  mkdir: (nodeId: string, mountId: string, relPath: string) => {
    const q = new URLSearchParams({ path: relPath });
    return request<{ path: string }>(`/api/vfs/nodes/${nodeId}/mounts/${mountId}/mkdir?${q.toString()}`, {
      method: "POST",
    });
  },
  deleteEntry: (nodeId: string, mountId: string, relPath: string) => {
    const q = new URLSearchParams({ path: relPath });
    return request<{ ok: boolean }>(`/api/vfs/nodes/${nodeId}/mounts/${mountId}/entry?${q.toString()}`, {
      method: "DELETE",
    });
  },
  zipUrl: (nodeId: string, mountId: string, relPath: string) => {
    const q = new URLSearchParams({ path: relPath });
    return `/api/vfs/nodes/${encodeURIComponent(nodeId)}/mounts/${encodeURIComponent(mountId)}/zip?${q.toString()}`;
  },
  renameEntry: (nodeId: string, mountId: string, from: string, to: string) =>
    request<{ ok: boolean; from: string; to: string }>(`/api/vfs/nodes/${nodeId}/mounts/${mountId}/rename`, {
      method: "POST",
      body: JSON.stringify({ from, to }),
    }),
  searchFiles: (q: string) =>
    request<{
      hits: {
        node_id: string;
        node_name: string;
        is_own_host: boolean;
        mount_id: string;
        mount_name: string;
        name: string;
        path: string;
        is_dir: boolean;
        size: number;
        mod_time: string;
        mime_type: string;
      }[];
    }>(`/api/vfs/search?q=${encodeURIComponent(q)}`),
  revealLocal: (nodeId: string, mountId: string, relPath: string) => {
    const q = new URLSearchParams({ path: relPath });
    return request<{ ok: boolean }>(`/api/vfs/nodes/${nodeId}/mounts/${mountId}/reveal?${q.toString()}`, {
      method: "POST",
    });
  },

  listSyncSubscriptions: () => request<{ subscriptions: SyncSubscription[] }>("/api/sync/subscriptions"),
  createSyncSubscription: (body: {
    source_node_id: string;
    source_mount_id: string;
    target_node_id: string;
    target_path: string;
  }) => request<{ id: string }>("/api/sync/subscriptions", { method: "POST", body: JSON.stringify(body) }),
  deleteSyncSubscription: (id: string) =>
    request<{ ok: boolean }>(`/api/sync/subscriptions/${encodeURIComponent(id)}`, { method: "DELETE" }),

  listTags: () => request<{ tags: TagSummary[] }>("/api/tags"),
  createTag: (body: { slug: string; description?: string }) =>
    request<{ tag: TagSummary }>("/api/tags", { method: "POST", body: JSON.stringify(body) }),
  attachTag: (body: { tag_slug: string; node_id: string; mount_id: string; rel_path: string; is_dir: boolean }) =>
    request<{ tag: TagSummary }>("/api/tags/attach", { method: "POST", body: JSON.stringify(body) }),
  detachTag: (body: { tag_slug: string; mount_id: string; rel_path: string }) =>
    request<{ ok: boolean }>("/api/tags/detach", { method: "DELETE", body: JSON.stringify(body) }),
  getTree: (slug: string) => request<{ slug: string; items: TreeItem[] }>(`/api/trees/${encodeURIComponent(slug)}`),

  listShares: () => request<{ shares: ShareLink[] }>("/api/shares"),
  checkShareSlug: (slug: string) =>
    request<{ slug: string; available: boolean; reason: string }>(
      `/api/shares/check-slug?slug=${encodeURIComponent(slug)}`,
    ),
  createShare: (body: {
    node_id: string;
    mount_id: string;
    rel_path: string;
    is_dir: boolean;
    title: string;
    mime_type: string;
    size_bytes: number;
    custom_slug?: string;
    password?: string;
    max_views?: number;
    expires_in_hours?: number;
  }) => request<{ share: ShareLink }>("/api/shares", { method: "POST", body: JSON.stringify(body) }),
  deleteShare: (slug: string) => request<{ ok: boolean }>(`/api/shares/${encodeURIComponent(slug)}`, { method: "DELETE" }),

  listAnnouncements: (all = false) =>
    request<{ announcements: Announcement[] }>(`/api/announcements${all ? "?all=1" : ""}`),
  createAnnouncement: (body: {
    title?: string;
    body: string;
    kind: AnnouncementKind;
    dismissible: boolean;
    expires_in_hours?: number;
  }) => request<{ announcement: Announcement }>("/api/announcements", { method: "POST", body: JSON.stringify(body) }),
  deleteAnnouncement: (id: string) =>
    request<{ ok: boolean }>(`/api/announcements/${encodeURIComponent(id)}`, { method: "DELETE" }),

  getPublicSettings: () => request<PublicNetworkConfig>("/api/settings/public"),
  getAdminSettings: () => request<HubSettings>("/api/settings"),
  saveAdminSettings: (body: HubSettings) =>
    request<HubSettings>("/api/settings", { method: "PATCH", body: JSON.stringify(body) }),
  testEdgeStorage: () => request<{ ok: boolean }>("/api/settings/test-edge", { method: "POST" }),
  sendP2POffer: (nodeId: string, sdp: string) =>
    request<{ sdp: string }>(`/api/p2p/nodes/${encodeURIComponent(nodeId)}/offer`, {
      method: "POST",
      body: JSON.stringify({ sdp }),
    }),

  listComputeNodes: () => request<{ nodes: NodeView[] }>("/api/compute/nodes"),
  listComputeJobs: () => request<{ jobs: ComputeJob[] }>("/api/compute/jobs"),

  listOIDCProviders: () =>
    request<{ providers: { id: string; name: string }[]; passkeys_enabled: boolean }>("/api/auth/oidc/providers"),
  /** The signed-in member's own linked app identity (keys and devices), and unlinking it. */
  myIdentity: () => request<AccountIdentity>("/api/auth/identity"),
  unlinkIdentity: () => request<{ revoked_keys: number }>("/api/auth/identity/unlink", { method: "POST" }),
  listPasskeys: () =>
    request<{
      rpId: string;
      userId: string;
      credentials: {
        id: string;
        passkeyUserId: string;
        name: string;
        aaguid: string;
        credentialDeviceType: "singleDevice" | "multiDevice";
        credentialBackedUp: boolean;
        transports: string[];
        registeredAt: number;
        lastUsedAt?: number;
        counter: number;
      }[];
    }>("/api/auth/passkeys"),
  renamePasskey: (id: string, name: string) =>
    request<{ ok: boolean }>(`/api/auth/passkeys/${encodeURIComponent(id)}`, {
      method: "PUT",
      body: JSON.stringify({ name }),
    }),
  deletePasskey: (id: string) =>
    request<{ ok: boolean }>(`/api/auth/passkeys/${encodeURIComponent(id)}`, {
      method: "DELETE",
    }),
  updateProfile: (body: { username: string; display_name: string }) =>
    request<{ user: User; rpId: string; userId: string }>("/api/auth/profile", {
      method: "PUT",
      body: JSON.stringify(body),
    }),

  listMountACLs: (nodeId?: string, mountId?: string) => {
    const q = new URLSearchParams();
    if (nodeId) q.set("node_id", nodeId);
    if (mountId) q.set("mount_id", mountId);
    const qs = q.toString();
    return request<{
      acls: {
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
        created_at: string;
      }[];
    }>(`/api/acls${qs ? `?${qs}` : ""}`);
  },
  upsertMountACL: (body: {
    node_id: string;
    mount_id: string;
    group_id: string;
    can_read: boolean;
    can_write: boolean;
    can_delete: boolean;
    can_share: boolean;
    can_compute: boolean;
  }) =>
    request<{ acl: unknown }>("/api/acls", {
      method: "PUT",
      body: JSON.stringify(body),
    }),
  deleteMountACL: (id: string, nodeId?: string) =>
    request<{ ok: boolean }>(`/api/acls/${encodeURIComponent(id)}${nodeId ? `?node_id=${encodeURIComponent(nodeId)}` : ""}`, {
      method: "DELETE",
    }),
  listMembers: () => request<{ members: MemberSummary[] }>("/api/members"),
  listAccessRules: (nodeId: string, mountId?: string) => {
    const q = new URLSearchParams({ node_id: nodeId });
    if (mountId !== undefined) q.set("mount_id", mountId);
    return request<{ rules: ShareUserRule[] }>(`/api/access-rules?${q.toString()}`);
  },
  upsertAccessRule: (body: { node_id: string; mount_id: string; user_id: string; access: ShareAccessLevel }) =>
    request<{ rule: ShareUserRule }>("/api/access-rules", {
      method: "PUT",
      body: JSON.stringify(body),
    }),
  deleteAccessRule: (id: string) =>
    request<{ ok: boolean }>(`/api/access-rules/${encodeURIComponent(id)}`, {
      method: "DELETE",
    }),
  convertOnAgent: async (nodeId: string, file: File, format: string, preset: string) => {
    const q = new URLSearchParams({
      node_id: nodeId,
      format,
      preset,
      filename: file.name,
    });
    const res = await fetch(`/api/compute/convert?${q.toString()}`, {
      method: "POST",
      credentials: "same-origin",
      body: file,
    });
    if (!res.ok) {
      const txt = await res.text();
      let msg = `Conversion failed (${res.status})`;
      try {
        msg = JSON.parse(txt).error || msg;
      } catch {}
      throw new Error(msg);
    }
    const blob = await res.blob();
    const baseName = file.name.replace(/\.[^.]+$/, "");
    return {
      blob,
      filename: `${baseName}.${format}`,
      encoder: res.headers.get("X-Ourchive-Encoder") || "ffmpeg",
      durationMs: Number(res.headers.get("X-Ourchive-Duration-Ms") || "0"),
    };
  },
};

export function formatBytes(bytes: number): string {
  if (bytes === 0) return "0 B";
  const units = ["B", "KB", "MB", "GB", "TB"];
  const i = Math.min(units.length - 1, Math.floor(Math.log(bytes) / Math.log(1024)));
  const val = bytes / 1024 ** i;
  return `${val < 10 && i > 0 ? val.toFixed(1) : Math.round(val)} ${units[i]}`;
}

export function formatDate(iso: string): string {
  try {
    return new Date(iso).toLocaleDateString(undefined, { month: "short", day: "numeric", year: "numeric" });
  } catch {
    return iso;
  }
}

export function formatMbps(bps: number): string {
  const mbps = (bps * 8) / 1_000_000;
  if (mbps < 0.05) return "0 Mbps";
  if (mbps < 10) return `${mbps.toFixed(1)} Mbps`;
  return `${Math.round(mbps)} Mbps`;
}
