/**
 * platform.ts — the one place the web build and the desktop-client build differ.
 *
 * The same React UI ships two ways:
 *   - web (`npm run build`): served by a hub; the page's origin *is* the hub.
 *   - client (`npm run build:client`, Vite mode "client"): bundled into the desktop app. The app's
 *     Go side answers `/api/*` by proxying to whichever hub is active, and offers a small
 *     `/_client/*` bridge for things only the app can do (switch hubs, browser sign-in, native
 *     downloads, the contributor agent).
 *
 * Components should ask this module (`isClient`, `hubOrigin()`, `openExternal()`, …) instead of
 * reading `window.location` or checking the build mode themselves.
 */
import { useSyncExternalStore } from "react";

/** True in the desktop-client build. Resolved at build time, so web bundles drop client-only code. */
export const isClient: boolean = import.meta.env.MODE === "client";

// ---- Client state (mirrors internal/clientcore.State) ----

export type AgentState = "idle" | "connecting" | "connected" | "retrying" | "failed";
export type AgentSummary = "none" | "ok" | "degraded" | "failed";

export interface AgentHubStatus {
  hub_url: string;
  node_id?: string;
  /** This computer's key for that hub (base64); matches its host in the device list. */
  public_key?: string;
  display_name?: string;
  state: AgentState;
  failures: number;
  max_retries: number;
  last_error?: string;
  next_retry_at?: string;
  connected_since?: string;
  /** Set when the hub refused this computer for good; it then waits without retrying. */
  rejected?: "unknown_node" | "key_mismatch";
}

export interface ClientHubInfo {
  reachable: boolean;
  name?: string;
  version?: string;
  api_version: number;
  compatible: boolean;
  error?: string;
}

/** A server waiting to be paired (`ourchive-agent pair`), as the hub describes it. */
export interface PendingServer {
  name: string;
  fingerprint: string;
  expires_at: string;
}

/** One entry in this identity's device list on a hub. */
export interface IdentityDevice {
  pubkey: string;
  kind: "device" | "server";
  name: string;
  fingerprint: string;
  /** This app install; it can't remove itself. */
  this: boolean;
}

export interface ClientHub {
  id: string;
  name: string;
  url: string;
  added_at: string;
  active: boolean;
  signed_in: boolean;
  info?: ClientHubInfo;
  /** This device's identity is on this hub. */
  identity_linked: boolean;
  /** This device signs in to the hub with its key by itself, without unlocking the identity. */
  key_sign_in?: boolean;
}

// ---- Identity (mirrors internal/clientidentity.Status and clientcore.IdentityView) ----

export type IdentityState = "none" | "locked" | "unlocked";
export type JoinChoice = "ask" | "profile" | "separate";

export interface ClientIdentityHub {
  hub_id: string;
  url: string;
  name: string;
  joined_at: string;
  separate_profile: boolean;
}

export interface ClientPreferences {
  join_identity: JoinChoice;
  identity_location: "device" | "offline";
  keep_unlocked: "ask" | "yes" | "no";
  missing_grace: string;
  /** This device's upload cap in Mbps across hubs ("0" = none). */
  upload_cap_mbps?: string;
}

export interface ClientIdentity {
  state: IdentityState;
  mode?: "password" | "password+secret";
  profile?: { display_name: string; email: string };
  hubs: ClientIdentityHub[];
  /** An unlock key is stored in the OS secure store. */
  keep_unlocked: boolean;
  /** This OS lets the app keep the identity unlocked. */
  secure_store: boolean;
  device_name: string;
  preferences: ClientPreferences;
  preferences_path?: string;
  notice?: string;
}

export interface JoinPreview {
  hub_url: string;
  hub_name: string;
  hub_id: string;
  profile: { display_name: string; email: string };
  member: boolean;
}

export interface CreatedIdentity {
  phrase?: string;
  secret_key?: string;
}

export interface ClientDownload {
  id: string;
  filename: string;
  path: string;
  bytes: number;
  total: number;
  state: "running" | "done" | "failed";
  error?: string;
}

export interface ClientState {
  /** Increases on every change; used to long-poll for the next one. */
  version: number;
  client_version: string;
  api_version: number;
  platform: {
    os: string;
    mobile: boolean;
    contributor: boolean;
    contributor_note?: string;
    /** The app's own background service holds this computer's sharing but doesn't answer. */
    service_stuck?: boolean;
    /** What ourchive-agent (the command-line agent) does here that the app can take over. */
    cli_agent?: string;
    hostname?: string;
  };
  hubs: ClientHub[];
  active_hub_id?: string;
  agent: AgentHubStatus[];
  agent_summary: AgentSummary;
  sign_in?: { hub_id: string; pending: boolean; error?: string; at: string };
  pending_enrollment?: { hub_url: string; hub_saved: boolean; received_at: string };
  /** A hub address from the website's "Open Ourchive app" button, waiting in Add hub. */
  suggested_hub?: { url: string; received_at: string };
  downloads: ClientDownload[];
  /** Absent in builds without identities. */
  identity?: ClientIdentity;
  /** An invite waiting in the join prompt (from an ourchive://join link or a paste). */
  pending_join?: { hub_url: string; received_at: string };
  /**
   * The website's "Sign in with the Ourchive app" (ourchive://signin), waiting for a click. With
   * `problem` set the app can't do it (hub not saved, identity not linked) and only says why.
   */
  pending_web_sign_in?: { hub_id?: string; hub_url: string; hub_name?: string; problem?: string; received_at: string };
}

let clientState: ClientState | null = null;
const listeners = new Set<() => void>();

function setClientState(next: ClientState) {
  clientState = next;
  listeners.forEach((l) => l());
}

/** The latest client state, or null in the web build. */
export function getClientState(): ClientState | null {
  return clientState;
}

/** React hook: re-renders on every client state change. Always null in the web build. */
/** "v1.2.3" for release versions, "dev build" for local builds, "unknown" when missing. */
export function formatVersion(v?: string): string {
  const s = (v ?? "").trim();
  if (!s) return "unknown";
  if (s === "dev") return "dev build";
  return s.startsWith("v") ? s : `v${s}`;
}

/** Whether the app and hub versions match (ignoring a leading "v"). */
export function sameVersion(a?: string, b?: string): boolean {
  const norm = (v?: string) => (v ?? "").trim().replace(/^v/, "");
  return norm(a) === norm(b);
}

export function useClientState(): ClientState | null {
  return useSyncExternalStore(
    (onChange) => {
      listeners.add(onChange);
      return () => listeners.delete(onChange);
    },
    () => clientState,
    () => null,
  );
}

/** The hub the UI is talking to, in the client build. */
export function activeClientHub(): ClientHub | undefined {
  return clientState?.hubs.find((h) => h.id === clientState?.active_hub_id);
}

/**
 * The hub's public origin, for anything shown to humans or shared (invite links, labels). In the
 * web build that is the page's own origin; in the client it is the active hub's address.
 */
export function hubOrigin(): string {
  if (isClient) return activeClientHub()?.url ?? "";
  return typeof window !== "undefined" ? window.location.origin : "";
}

/** Host part of hubOrigin(), e.g. "archive.example.com". */
export function hubHost(): string {
  try {
    return new URL(hubOrigin()).host;
  } catch {
    return "";
  }
}

// ---- Bridge calls (client build only) ----

async function bridge<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(path, {
    ...init,
    headers: {
      "X-Ourchive-Client": "1",
      ...(init?.body && !(init.body instanceof Blob) ? { "Content-Type": "application/json" } : {}),
      ...(init?.headers ?? {}),
    },
  });
  const text = await res.text();
  const data = text ? JSON.parse(text) : {};
  if (!res.ok) throw new Error(data.error || `Request failed (${res.status})`);
  return data as T;
}

const post = <T>(path: string, body?: unknown) =>
  bridge<T>(path, { method: "POST", body: body === undefined ? undefined : JSON.stringify(body) });

export const clientBridge = {
  addHub: (url: string, name = "", force = false) => post<ClientHub>("/_client/hubs", { url, name, activate: true, force }),
  removeHub: (id: string) => bridge<{ ok: boolean }>(`/_client/hubs/${encodeURIComponent(id)}`, { method: "DELETE" }),
  dismissHubSuggestion: () => bridge<{ ok: boolean }>("/_client/hub-suggestion", { method: "DELETE" }),
  activateHub: (id: string) => post<{ ok: boolean }>(`/_client/hubs/${encodeURIComponent(id)}/activate`),
  signInWithBrowser: (id: string) => post<{ ok: boolean }>(`/_client/hubs/${encodeURIComponent(id)}/sign-in`),
  retryAgent: (hubURL = "") => post<{ ok: boolean }>("/_client/agent/retry", { hub_url: hubURL }),
  removeAgentHub: (hubURL: string) => post<{ ok: boolean }>("/_client/agent/remove", { hub_url: hubURL }),
  enrollActiveHub: (token: string, name: string, readOnly: boolean) =>
    post<{ ok: boolean }>("/_client/agent/enroll", { token, name, read_only: readOnly }),
  answerEnrollment: (accept: boolean, name = "", readOnly = false) =>
    post<{ ok: boolean }>("/_client/agent/enrollment", { accept, name, read_only: readOnly }),
  download: (path: string, filename: string) =>
    post<{ started: boolean }>("/_client/download", { path, filename }),
  linkHub: (id: string) => post<{ ok: boolean }>(`/_client/hubs/${encodeURIComponent(id)}/link`),
  /** "Add a server": which server a pairing code belongs to, then approving it. */
  lookupServer: (id: string, code: string) =>
    post<PendingServer>(`/_client/hubs/${encodeURIComponent(id)}/pairing/lookup`, { code }),
  approveServer: (id: string, code: string) =>
    post<PendingServer>(`/_client/hubs/${encodeURIComponent(id)}/pairing/approve`, { code }),
  /** This identity's device list on a hub, and removing a device (or server) from it. */
  listDevices: (id: string) => bridge<{ devices: IdentityDevice[] }>(`/_client/hubs/${encodeURIComponent(id)}/devices`),
  removeDevice: (id: string, pubkey: string) =>
    post<{ ok: boolean }>(`/_client/hubs/${encodeURIComponent(id)}/devices/remove`, { pubkey }),
  /** A device by name on every hub (its key differs per hub), and removing the confirmed matches. */
  findDevice: (name: string, kind: string) =>
    post<{ matches: { hub_id: string; hub_name: string; pubkey: string }[]; failed: Record<string, string> }>("/_client/devices/find", {
      name,
      kind,
    }),
  removeDeviceEverywhere: (name: string, kind: string, pubkeys: string[]) =>
    post<{ removed: number; failed: Record<string, string> }>("/_client/devices/remove-everywhere", { name, kind, pubkeys }),
  identitySignIn: (id: string) => post<{ ok: boolean }>(`/_client/hubs/${encodeURIComponent(id)}/identity-sign-in`),
  /** Opens the hub in the default browser, already signed in with the identity. */
  openInBrowser: (id: string) => post<{ ok: boolean }>(`/_client/hubs/${encodeURIComponent(id)}/open-in-browser`),
  /** The answer to the website's "Sign in with the Ourchive app". */
  answerWebSignIn: (accept: boolean) => post<{ ok: boolean }>("/_client/web-sign-in", { accept }),
  /** Approve a folder a hub asked this computer to share (hubs can only ask). */
  approveFolder: (hubUrl: string, path: string) => post<{ ok: boolean }>("/_client/agent/approve-folder", { hub_url: hubUrl, path }),
  /**
   * The folder or file picker for this computer, shown over the app's window. The pick is approved
   * for that hub; the answer has the same shape as the hub's pick-folder and pick-file.
   */
  pickLocal: (hubUrl: string, kind: "folder" | "file") =>
    post<{ path?: string; name?: string; kind?: "folder" | "file"; cancelled?: boolean }>("/_client/agent/pick", {
      hub_url: hubUrl,
      kind,
    }),
  /** When the app's background service doesn't answer: try it again, or stop it and share from the window. */
  serviceAction: (action: "retry" | "stop") => post<{ ok: boolean }>("/_client/agent/service", { action }),
  /** Takes over from ourchive-agent (platform.cli_agent); says what happened. */
  takeOverFromCLI: () =>
    post<{ ok: boolean; message?: string }>("/_client/agent/service", { action: "take-over" }),
  saveBlob: (blob: Blob, filename: string) =>
    bridge<{ saved: boolean; path: string }>(`/_client/save-blob?filename=${encodeURIComponent(filename)}`, {
      method: "POST",
      body: blob,
    }),
};

export async function copyText(text: string): Promise<boolean> {
  if (typeof navigator !== "undefined" && navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      // Fall through to execCommand fallback for non-secure HTTP contexts.
    }
  }
  if (typeof document === "undefined") return false;
  const ta = document.createElement("textarea");
  ta.value = text;
  ta.setAttribute("readonly", "");
  ta.style.position = "fixed";
  ta.style.opacity = "0";
  ta.style.pointerEvents = "none";
  document.body.appendChild(ta);
  ta.select();
  let ok = false;
  try {
    ok = document.execCommand("copy");
  } catch {
    ok = false;
  } finally {
    document.body.removeChild(ta);
  }
  return ok;
}

interface ProfileFields {
  display_name: string;
  email: string;
}

interface NewIdentityFields extends ProfileFields {
  password: string;
  use_secret_key: boolean;
  passphrase: string;
}

/** The identity part of the bridge (client build only). */
export const identityBridge = {
  create: (f: NewIdentityFields) => post<CreatedIdentity>("/_client/identity/create", f),
  restorePhrase: (f: NewIdentityFields & { phrase: string }) => post<CreatedIdentity>("/_client/identity/restore-phrase", f),
  /** file is the identity file's bytes, base64-encoded. */
  restoreFile: (file: string, password: string, secretKey: string) =>
    post<{ ok: boolean }>("/_client/identity/restore-file", { file, password, secret_key: secretKey }),
  unlock: (password: string, secretKey: string) => post<{ ok: boolean }>("/_client/identity/unlock", { password, secret_key: secretKey }),
  lock: () => post<{ ok: boolean }>("/_client/identity/lock"),
  keepUnlocked: (keep: boolean) => post<{ ok: boolean }>("/_client/identity/keep-unlocked", { keep }),
  exportFile: () => post<{ saved: boolean; path?: string }>("/_client/identity/export"),
  updateProfile: (f: ProfileFields) => post<{ ok: boolean }>("/_client/identity/profile", f),
  setPreference: (key: string, value: string) => post<ClientPreferences>("/_client/preferences", { key, value }),
  /** With input, holds a new invite; without, previews the one already waiting. */
  joinPreview: (input = "", hub = "") =>
    post<{ preview: JoinPreview; remembered: JoinChoice }>("/_client/identity/join/preview", { input, hub }),
  join: (choice: "profile" | "separate", profile: ProfileFields | null, remember: boolean) =>
    post<ClientHub>("/_client/identity/join", { choice, profile: profile ?? { display_name: "", email: "" }, remember }),
  joinCancel: () => post<{ ok: boolean }>("/_client/identity/join/cancel"),
};

// ---- Host health (mirrors internal/hosthealth.Report; client build only) ----

export type HealthStatus = "ok" | "unavailable" | "missing" | "replaced" | "moved" | "changed";
export type HealthAction = "remove" | "relink" | "accept" | "ignore" | "unignore";

/** One of this computer's shares, as this computer last checked it. */
export interface HostHealthShare {
  id: string;
  name: string;
  kind: "folder" | "file";
  path: string;
  status: HealthStatus;
  detail?: string;
  /** When this computer first saw the status. */
  since: string;
  ignored?: boolean;
  /** When removing the share is (or was first) offered, for a missing or unavailable share. */
  remove_from?: string;
  /** Where a moved single-file share's file is now. */
  new_path?: string;
  actions: HealthAction[];
}

/** A file or folder a hub points to (a share link, a tag) that isn't ok. */
export interface HostHealthFile {
  ref: string;
  mount_id: string;
  share_name?: string;
  path: string;
  is_dir?: boolean;
  label?: string;
  status: HealthStatus;
  detail?: string;
  since: string;
  ignored?: boolean;
  new_path?: string;
  actions: HealthAction[];
}

export interface HostHealthHub {
  hub_url: string;
  node_name?: string;
  connected: boolean;
  /** The hub takes relink, remove and follow-the-move from here. */
  hub_actions: boolean;
  read_only?: boolean;
  last_file_check?: string;
  next_file_check?: string;
  file_check_busy?: boolean;
  files_checked: number;
  shares: HostHealthShare[];
  files: HostHealthFile[];
}

export interface HostHealthEvent {
  at: string;
  hub?: string;
  mount_id?: string;
  ref?: string;
  name?: string;
  kind: "check" | "status" | "action" | "removed";
  from?: HealthStatus;
  to?: HealthStatus;
  detail?: string;
}

export interface HostHealthReport {
  hubs: HostHealthHub[];
  /** Newest first. */
  events: HostHealthEvent[];
  grace_seconds: number;
  file_check_seconds: number;
  /** This OS can find a moved file by its ID (Windows). */
  moved_lookup: boolean;
  log_path?: string;
}

export interface HostHealthActionRequest {
  hub_url: string;
  action: HealthAction | "check-files";
  mount_id?: string;
  ref?: string;
  path?: string;
}

/** The Host health page's bridge: this computer's own record, never the hub's. */
export const hostHealthBridge = {
  report: () => bridge<HostHealthReport>("/_client/host-health"),
  act: (req: HostHealthActionRequest) => post<{ ok: boolean; message?: string }>("/_client/host-health/action", req),
};

/** Encodes bytes as base64 for the bridge (Go reads JSON strings into []byte that way). */
export function bytesToBase64(bytes: Uint8Array): string {
  let out = "";
  for (let i = 0; i < bytes.length; i += 0x8000) {
    out += String.fromCharCode(...bytes.subarray(i, i + 0x8000));
  }
  return btoa(out);
}

/** Opens an http(s) link outside the app: a new tab on the web, the system browser in the client. */
export function openExternal(url: string): void {
  if (!isClient) {
    window.open(url, "_blank", "noopener,noreferrer");
    return;
  }
  void post("/_client/open-external", { url }).catch((err) => console.warn("open-external failed", err));
}

// ---- Startup ----

/**
 * Must be awaited before the first render. In the client build it loads the initial state,
 * subscribes to changes, and routes downloads and external links to the OS (a webview would
 * otherwise navigate away from the app, or silently drop the file). In the web build it only
 * notes a landing from the app's browser sign-in (captureAppSignInLanding).
 */
export async function initPlatform(): Promise<void> {
  if (!isClient) {
    captureAppSignInLanding();
    return;
  }
  try {
    setClientState(await bridge<ClientState>("/_client/state"));
  } catch (err) {
    console.error("client bridge unavailable", err);
  }
  void followClientState();
  document.addEventListener("click", interceptLinkClick, true);
}

/**
 * Long-polls `/_client/state?since=<version>` for changes. Not EventSource: WebView2 under Wails
 * only delivers a response once the handler returns, so a stream would never arrive on Windows.
 */
async function followClientState(): Promise<never> {
  for (;;) {
    try {
      const next = await bridge<ClientState>(`/_client/state?since=${clientState?.version ?? 0}`);
      setClientState(next);
    } catch {
      await new Promise((r) => window.setTimeout(r, 2000));
    }
  }
}

function suggestedFilename(url: URL, anchor: HTMLAnchorElement): string {
  if (anchor.download) return anchor.download;
  const p = url.searchParams.get("path");
  const base = (p ?? url.pathname).split("/").filter(Boolean).pop() || "download";
  return url.pathname.endsWith("/zip") ? `${base}.zip` : base;
}

/** Client build: send hub file links to a native save dialog and other sites to the browser. */
function interceptLinkClick(e: MouseEvent) {
  if (e.defaultPrevented || e.button !== 0) return;
  const anchor = (e.target as Element | null)?.closest?.("a[href]") as HTMLAnchorElement | null;
  if (!anchor) return;
  const raw = anchor.getAttribute("href") ?? "";
  if (raw === "" || raw.startsWith("#")) return;

  if (raw.startsWith("blob:")) {
    e.preventDefault();
    const name = anchor.download || "download";
    void fetch(raw)
      .then((r) => r.blob())
      .then((b) => clientBridge.saveBlob(b, name))
      .catch((err) => console.error("save failed", err));
    return;
  }

  let url: URL;
  try {
    url = new URL(anchor.href, window.location.href);
  } catch {
    return;
  }
  if (url.origin === window.location.origin) {
    if (url.pathname.startsWith("/api/") || url.pathname.startsWith("/downloads/")) {
      e.preventDefault();
      void clientBridge
        .download(url.pathname + url.search, suggestedFilename(url, anchor))
        .catch((err) => console.error("download failed", err));
    }
    return;
  }
  if (url.protocol === "http:" || url.protocol === "https:") {
    e.preventDefault();
    openExternal(url.href);
  }
}

// ---- Web build: the hub side of the client's browser sign-in ----

const CLIENT_AUTH_KEY = "ourchive-client-auth";

export interface PendingClientAuth {
  challenge: string;
  state: string;
}

/**
 * The desktop app opens `https://<hub>/?client_auth=…&client_state=…` in the system browser. Keep
 * the request across sign-in redirects (SSO leaves and comes back), and tidy the address bar.
 */
export function capturePendingClientAuth(): PendingClientAuth | null {
  if (isClient || typeof window === "undefined") return null;
  try {
    const url = new URL(window.location.href);
    const challenge = url.searchParams.get("client_auth");
    const state = url.searchParams.get("client_state");
    if (challenge && state) {
      sessionStorage.setItem(CLIENT_AUTH_KEY, JSON.stringify({ challenge, state }));
      url.searchParams.delete("client_auth");
      url.searchParams.delete("client_state");
      window.history.replaceState({}, "", url.toString());
    }
    const raw = sessionStorage.getItem(CLIENT_AUTH_KEY);
    return raw ? (JSON.parse(raw) as PendingClientAuth) : null;
  } catch {
    return null;
  }
}

export function clearPendingClientAuth(): void {
  try {
    sessionStorage.removeItem(CLIENT_AUTH_KEY);
  } catch {}
}

// ---- Web build: signing in with the Ourchive app ----

// Set once this browser has used the app with this hub: it landed signed in by the app, or it
// approved the app's own browser sign-in. The sign-in page then offers the app first.
const APP_USED_KEY = "ourchive-app-used";

export function appUsedHere(): boolean {
  try {
    return localStorage.getItem(APP_USED_KEY) === "1";
  } catch {
    return false;
  }
}

export function rememberAppUsed(): void {
  try {
    localStorage.setItem(APP_USED_KEY, "1");
  } catch {}
}

/**
 * The hub sends a browser the app signed in to `/?signed_in=app` (the one-time code is already
 * gone from the address). Remember that this browser has used the app, and tidy the address bar.
 */
export function captureAppSignInLanding(): boolean {
  if (isClient || typeof window === "undefined") return false;
  try {
    const url = new URL(window.location.href);
    if (url.searchParams.get("signed_in") !== "app") return false;
    url.searchParams.delete("signed_in");
    window.history.replaceState({}, "", url.toString());
    rememberAppUsed();
    return true;
  } catch {
    return false;
  }
}

/**
 * Link for the website's "Sign in with the Ourchive app" button. It only names this hub: the app
 * asks for a click, then opens the hub's saved address in the default browser, signed in with the
 * identity.
 */
export function appSignInLink(): string {
  return `ourchive://signin?${new URLSearchParams({ hub: hubOrigin() }).toString()}`;
}

/**
 * Link for the website's "Open Ourchive app" button. It carries this hub's address: the app switches
 * to the hub if it has it, or pre-fills Add hub for the user to confirm. It never adds or signs in.
 */
export function openAppLink(): string {
  const hub = hubOrigin();
  return hub ? `ourchive://open?${new URLSearchParams({ hub }).toString()}` : "ourchive://open";
}

/** Link that opens the desktop app and asks it to contribute this machine to the hub. */
export function enrollDeepLink(token: string, name?: string): string {
  const q = new URLSearchParams({ hub: hubOrigin(), token });
  if (name) q.set("name", name);
  return `ourchive://enroll?${q.toString()}`;
}
