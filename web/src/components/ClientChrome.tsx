/**
 * ClientChrome — UI that only exists in the desktop-client build: the hub switcher, the
 * first-run "add a hub" screen, the contribution confirmation for ourchive://enroll links, the
 * "This computer" contributor card, and client status banners.
 *
 * Everything here reads `useClientState()` and talks to the app through `clientBridge`; the web
 * build never renders these components.
 */
import { FormEvent, ReactNode, useEffect, useMemo, useRef, useState } from "react";
import { Check, ChevronDown, ExternalLink, Globe, KeyRound, Link2, Monitor, Plus, RefreshCw, X } from "lucide-react";
import { api, NodeView } from "../api";
import {
  AgentHubStatus,
  ClientHub,
  ClientState,
  activeClientHub,
  clientBridge,
  formatVersion,
  IdentityDevice,
  PendingServer,
  sameVersion,
  useClientState,
} from "../platform";
import { IdentityLayer, openIdentityPanel } from "./IdentityChrome";
import { ModalDialog } from "./ModalDialog";
import { createEnrollTokenFor, findReconnectable, ReconnectChoice } from "./ReconnectChoice";
import { StickyMessage } from "./StickyBannerStack";
import { useFitToViewport } from "./useFitToViewport";
import { askConfirm } from "./Dialogs";

function errorText(err: unknown, fallback: string) {
  return err instanceof Error ? err.message : fallback;
}

// ---- Root ----

/**
 * ClientRoot decides what the app window shows: the first-run screen, or the regular App for the
 * active hub. The App is re-mounted whenever the active hub changes or a browser sign-in
 * completes, so every view starts clean against the new hub.
 */
export function ClientRoot({ renderApp }: { renderApp: (key: string) => ReactNode }) {
  const st = useClientState();
  const hub = st ? st.hubs.find((h) => h.id === st.active_hub_id) : undefined;
  const signInEpoch = st?.sign_in && !st.sign_in.pending && !st.sign_in.error && st.sign_in.hub_id === hub?.id ? st.sign_in.at : "";

  if (!st) {
    return (
      <div className="auth-stage">
        <div className="auth-card card">
          <p className="page-sub">Starting ourchive…</p>
        </div>
      </div>
    );
  }
  return (
    <>
      {hub ? renderApp(`${hub.id}:${signInEpoch}`) : <ClientWelcome />}
      <EnrollmentPrompt state={st} />
      <WebSignInPrompt state={st} />
      <IdentityLayer />
    </>
  );
}

// ---- ourchive://signin confirmation (the website's "Sign in with the Ourchive app") ----

function WebSignInPrompt({ state }: { state: ClientState }) {
  const pending = state.pending_web_sign_in;
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const key = pending ? pending.received_at : "";
  useEffect(() => setError(null), [key]);

  async function answer(accept: boolean) {
    setError(null);
    setBusy(true);
    try {
      await clientBridge.answerWebSignIn(accept);
    } catch (err) {
      setError(errorText(err, "Couldn't sign your browser in"));
    } finally {
      setBusy(false);
    }
  }

  const host = pending ? pending.hub_url.replace(/^https?:\/\//, "") : "";
  const open = Boolean(pending) || error !== null;
  return (
    <ModalDialog
      open={open}
      title={pending?.problem ? "Can't sign your browser in" : "Sign in to the website?"}
      onClose={() => (pending ? void answer(false) : setError(null))}
    >
      <div className="form-stack">
        {pending?.problem ? (
          <p className="page-sub" style={{ marginTop: 0 }}>
            {pending.problem}
          </p>
        ) : pending ? (
          <>
            <p className="page-sub" style={{ marginTop: 0 }}>
              <strong className="mono">{host}</strong> asked this app to sign your browser in to{" "}
              {pending.hub_name ?? host}. Your identity signs you in: the app opens the site in your default browser,
              already signed in, with no password.
            </p>
            <p className="page-sub" style={{ marginTop: 0 }}>
              Continue only if you just pressed &quot;Sign in with the ourchive app&quot; on that site.
            </p>
          </>
        ) : null}
        {error && (
          <div className="alert-error" role="alert">
            {error}
          </div>
        )}
        <div className="modal-actions">
          {pending?.problem || !pending ? (
            <button type="button" className="btn btn-primary" disabled={busy} onClick={() => (pending ? void answer(false) : setError(null))}>
              Close
            </button>
          ) : (
            <>
              <button type="button" className="btn" disabled={busy} onClick={() => void answer(false)}>
                Not now
              </button>
              <button type="button" className="btn btn-primary" disabled={busy} onClick={() => void answer(true)}>
                {busy ? "Opening your browser…" : "Sign in in my browser"}
              </button>
            </>
          )}
        </div>
      </div>
    </ModalDialog>
  );
}

// ---- Hub switcher ----

export function HubSwitcher() {
  const st = useClientState();
  const [open, setOpen] = useState(false);
  const [adding, setAdding] = useState(false);
  const [busyId, setBusyId] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const wrapRef = useRef<HTMLDivElement>(null);
  const menuRef = useRef<HTMLDivElement>(null);
  useFitToViewport(menuRef, open && !!st, "left");
  const suggested = st?.suggested_hub;
  const suggestedKey = suggested ? `${suggested.url} ${suggested.received_at}` : "";

  // The website's "Open Ourchive app" button suggested a hub this app doesn't have yet.
  useEffect(() => {
    if (suggestedKey) setAdding(true);
  }, [suggestedKey]);

  function closeAdding() {
    setAdding(false);
    if (suggested) void clientBridge.dismissHubSuggestion().catch(() => {});
  }

  useEffect(() => {
    if (!open) return;
    function onDoc(e: MouseEvent) {
      if (wrapRef.current && !wrapRef.current.contains(e.target as Node)) setOpen(false);
    }
    function onKey(e: KeyboardEvent) {
      if (e.key === "Escape") setOpen(false);
    }
    document.addEventListener("mousedown", onDoc);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDoc);
      document.removeEventListener("keydown", onKey);
    };
  }, [open]);

  if (!st) return null;
  const active = activeClientHub();

  async function run(id: string, fn: () => Promise<unknown>) {
    setError(null);
    setNotice(null);
    setBusyId(id);
    try {
      await fn();
    } catch (err) {
      setError(errorText(err, "Something went wrong"));
    } finally {
      setBusyId(null);
    }
  }

  return (
    <div className="hub-switcher-wrap" ref={wrapRef}>
      <button type="button" className="btn" aria-haspopup="dialog" aria-expanded={open} onClick={() => setOpen((v) => !v)}>
        <Globe size={14} strokeWidth={1.6} />
        <span>{active?.name ?? "Choose a hub"}</span>
        <ChevronDown size={13} strokeWidth={1.6} />
      </button>

      {open && (
        <div className="hub-switcher card" role="dialog" aria-label="Hubs" ref={menuRef}>
          {st.hubs.map((h) => (
            <div key={h.id} className="hub-row" aria-current={h.active ? "true" : undefined}>
              <button
                type="button"
                className="hub-row-main"
                disabled={busyId !== null}
                onClick={() =>
                  h.active
                    ? setOpen(false)
                    : void run(h.id, async () => {
                        await clientBridge.activateHub(h.id);
                        setOpen(false);
                      })
                }
              >
                <span className={`dot ${h.info && !h.info.reachable ? "offline" : h.signed_in ? "" : "paused"}`} />
                <span className="hub-row-text">
                  <span className="hub-row-name">{h.name}</span>
                  <span className="hub-row-url">
                    {h.url.replace(/^https?:\/\//, "")}
                    {h.signed_in ? "" : " · signed out"}
                  </span>
                </span>
                {h.active && <Check size={14} strokeWidth={1.8} />}
              </button>
              {st.identity?.state === "unlocked" && h.signed_in && !h.identity_linked && (
                <button
                  type="button"
                  className="btn btn-sm"
                  title={`Use your identity to sign in to ${h.name} from now on`}
                  disabled={busyId !== null}
                  onClick={() => void run(h.id, () => clientBridge.linkHub(h.id))}
                >
                  <Link2 size={12} />
                  <span>Link</span>
                </button>
              )}
              {h.identity_linked && (h.signed_in || h.key_sign_in || st.identity?.state === "unlocked") && (
                <button
                  type="button"
                  className="hub-icon-btn"
                  title={`Open ${h.name} in your browser, signed in with your identity`}
                  aria-label={`Open ${h.name} in your browser`}
                  disabled={busyId !== null}
                  onClick={() =>
                    void run(h.id, async () => {
                      await clientBridge.openInBrowser(h.id);
                      setNotice(`Opened ${h.url.replace(/^https?:\/\//, "")} in your browser, signed in.`);
                    })
                  }
                >
                  <ExternalLink size={12} />
                </button>
              )}
              <button
                type="button"
                className="hub-remove-btn"
                title={`Remove ${h.name}`}
                aria-label={`Remove hub ${h.name}`}
                disabled={busyId !== null}
                onClick={async () => {
                  const hasAgent = st.agent.some((a) => a.hub_url === h.url);
                  if (
                    !(await askConfirm(
                      hasAgent
                        ? `Remove ${h.name} from this app and stop this computer from contributing to it? None of your folders or files on disk will be deleted.`
                        : `Remove ${h.name} from this app? You can add it again later.`,
                      {
                        title: "Remove hub",
                        confirmLabel: "Remove",
                        danger: true,
                      }
                    ))
                  )
                    return;
                  void run(h.id, async () => {
                    await clientBridge.removeHub(h.id);
                    if (hasAgent) {
                      await clientBridge.removeAgentHub(h.url);
                    }
                  });
                }}
              >
                <X size={11} />
              </button>
            </div>
          ))}
          {error && (
            <div className="alert-error" role="alert">
              {error}
            </div>
          )}
          {notice && (
            <div className="field-hint" role="status">
              {notice}
            </div>
          )}
          <div className="hub-switcher-actions">
            <button type="button" className="btn btn-sm" onClick={() => setAdding(true)}>
              <Plus size={13} strokeWidth={1.6} />
              <span>Add hub</span>
            </button>
            {st.identity && (
              <>
                <button
                  type="button"
                  className="btn btn-sm"
                  onClick={() => {
                    setOpen(false);
                    openIdentityPanel("join");
                  }}
                >
                  <span>Join with an invite</span>
                </button>
                <button
                  type="button"
                  className="btn btn-sm"
                  onClick={() => {
                    setOpen(false);
                    openIdentityPanel("identity");
                  }}
                >
                  <KeyRound size={13} strokeWidth={1.6} />
                  <span>Your identity</span>
                </button>
              </>
            )}
          </div>
        </div>
      )}

      <ModalDialog open={adding} title="Add an ourchive hub" onClose={closeAdding}>
        <AddHubForm
          suggestedUrl={suggested?.url}
          onDone={() => {
            setAdding(false);
            setOpen(false);
          }}
          onCancel={closeAdding}
        />
      </ModalDialog>
    </div>
  );
}

function AddHubForm({
  onDone,
  onCancel,
  suggestedUrl,
}: {
  onDone: () => void;
  onCancel?: () => void;
  /** From the website's "Open Ourchive app" button; filled in, never added without a click. */
  suggestedUrl?: string;
}) {
  const [url, setUrl] = useState(suggestedUrl ?? "");
  useEffect(() => {
    if (suggestedUrl) setUrl(suggestedUrl);
  }, [suggestedUrl]);
  const fromWebsite = !!suggestedUrl && url === suggestedUrl;
  const [name, setName] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [canForce, setCanForce] = useState(false);

  async function submit(e: FormEvent, force = false) {
    e.preventDefault();
    setError(null);
    setBusy(true);
    try {
      await clientBridge.addHub(url, name, force);
      onDone();
    } catch (err) {
      setError(errorText(err, "Could not add hub"));
      setCanForce(true);
    } finally {
      setBusy(false);
    }
  }

  return (
    <form className="form-stack" onSubmit={(e) => void submit(e)}>
      <div className="field">
        <label htmlFor="client-hub-url">Hub address</label>
        <span id="client-hub-url-hint" className="field-hint">
          {fromWebsite
            ? "Filled in from the website you opened the app from. Check that it's your group's hub before adding it."
            : "The address you use to open your group's ourchive in a browser."}
        </span>
        <input
          id="client-hub-url"
          type="text"
          className="mono"
          required
          autoFocus
          spellCheck={false}
          aria-describedby="client-hub-url-hint"
          placeholder="archive.example.com"
          value={url}
          onChange={(e) => {
            setUrl(e.target.value);
            setCanForce(false);
          }}
        />
      </div>
      <div className="field">
        <label htmlFor="client-hub-name">Label (optional)</label>
        <input
          id="client-hub-name"
          type="text"
          placeholder="Defaults to the hub's own name"
          value={name}
          onChange={(e) => setName(e.target.value)}
        />
      </div>
      {error && (
        <div className="alert-error" role="alert">
          {error}
        </div>
      )}
      <div className="modal-actions">
        {onCancel && (
          <button type="button" className="btn" onClick={onCancel}>
            Cancel
          </button>
        )}
        {canForce && (
          <button type="button" className="btn" disabled={busy} onClick={(e) => void submit(e, true)}>
            Add anyway
          </button>
        )}
        <button type="submit" className="btn btn-primary" disabled={busy}>
          {busy ? "Checking…" : "Add hub"}
        </button>
      </div>
    </form>
  );
}

// ---- First run ----

function ClientWelcome() {
  const st = useClientState();
  return (
    <div className="auth-stage client-welcome">
      <div className="auth-card card">
        <div className="auth-brand">
          <span className="brand-mark" aria-hidden="true">
            <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
              <path d="M4 7h16M4 12h16M4 17h10" />
            </svg>
          </span>
          <span>ourchive</span>
        </div>
        <h1 className="page-title" style={{ marginTop: 16 }}>
          Connect to your archive
        </h1>
        <p className="page-sub" style={{ marginBottom: 24 }}>
          Add the hub your group uses. You can add more hubs later and switch between them from the top bar.
        </p>
        <AddHubForm onDone={() => {}} suggestedUrl={st?.suggested_hub?.url} />
        {st?.identity && (
          <div className="welcome-identity">
            <p className="field-hint">Got an invite? Join with an ourchive identity instead: one identity works on every hub.</p>
            <div className="identity-choices">
              <button type="button" className="btn" onClick={() => openIdentityPanel("join")}>
                Join with an invite
              </button>
              <button type="button" className="btn" onClick={() => openIdentityPanel("identity")}>
                {st.identity.state === "none" ? "Set up or restore your identity" : "Your identity"}
              </button>
            </div>
          </div>
        )}
      </div>
    </div>
  );
}

// ---- Browser sign-in (AuthView in the client build) ----

/**
 * The app's main way to sign in, shown above the password form. It opens the hub's website in the
 * browser, where an existing sign-in (password, passkey or SSO) approves the app in one step. Passkey
 * and SSO buttons only work on the hub's own website, so this replaces them.
 */
export function BrowserSignInButton() {
  const st = useClientState();
  const hub = activeClientHub();
  const [error, setError] = useState<string | null>(null);
  if (!hub) return null;
  const pending = st?.sign_in?.pending && st.sign_in.hub_id === hub.id;
  const failed = st?.sign_in && !st.sign_in.pending && st.sign_in.hub_id === hub.id ? st.sign_in.error : undefined;
  const ident = st?.identity;
  const identityFirst = !!(hub.identity_linked && ident);
  // The device signs in with its key while the identity is locked once it holds a certificate.
  const canKeySignIn = ident?.state === "unlocked" || !!hub.key_sign_in;
  const host = hub.url.replace(/^https?:\/\//, "");

  return (
    <div className="browser-signin">
      {identityFirst && (
        <button
          type="button"
          className="btn btn-primary"
          onClick={() => {
            setError(null);
            if (!canKeySignIn) {
              openIdentityPanel("identity");
              return;
            }
            clientBridge.identitySignIn(hub.id).catch((err) => setError(errorText(err, "Couldn't sign in with your identity")));
          }}
        >
          <KeyRound size={14} strokeWidth={1.6} />
          <span>{canKeySignIn ? "Sign in with your identity" : "Unlock your identity to sign in"}</span>
        </button>
      )}
      <button
        type="button"
        className={identityFirst ? "btn" : "btn btn-primary"}
        aria-describedby="browser-signin-hint"
        onClick={() => {
          setError(null);
          clientBridge.signInWithBrowser(hub.id).catch((err) => setError(errorText(err, "Could not open your browser")));
        }}
      >
        <Globe size={14} strokeWidth={1.6} />
        <span>{pending ? "Open your browser again" : "Sign in with your browser"}</span>
      </button>
      <span id="browser-signin-hint" className="field-hint">
        {pending
          ? `Approve the app on ${host} in your browser, then come back here.`
          : `Opens ${host} in your browser. If you're already signed in there, you only need to approve the app. Passkeys and SSO work there too.`}
      </span>
      {(error || failed) && (
        <div className="alert-error" role="alert">
          {error || failed}
        </div>
      )}
    </div>
  );
}

// ---- ourchive://enroll confirmation ----

function EnrollmentPrompt({ state }: { state: ClientState }) {
  const pending = state.pending_enrollment;
  const [name, setName] = useState("");
  const [readOnly, setReadOnly] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function answer(accept: boolean) {
    setError(null);
    setBusy(true);
    try {
      await clientBridge.answerEnrollment(accept, name, readOnly);
    } catch (err) {
      setError(errorText(err, "Could not connect this computer"));
    } finally {
      setBusy(false);
    }
  }

  return (
    <ModalDialog open={Boolean(pending)} title="Contribute this computer?" onClose={() => void answer(false)}>
      {pending && (
        <div className="form-stack">
          <p className="page-sub" style={{ marginTop: 0 }}>
            <strong className="mono">{pending.hub_url}</strong> asked to connect this computer as a contributor
            {pending.hub_saved ? "." : ". This hub isn't in your list yet; it will be added."}
          </p>
          <p className="page-sub" style={{ marginTop: 0 }}>
            Contributing lets you share folders from this computer through that hub. Only continue if you started
            this from a hub you trust.
          </p>
          <div className="field">
            <label htmlFor="enroll-prompt-name">Machine name (optional)</label>
            <input
              id="enroll-prompt-name"
              type="text"
              placeholder="Defaults to this computer's name"
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
          </div>
          <label style={{ display: "flex", gap: 8, alignItems: "center" }}>
            <input type="checkbox" checked={readOnly} onChange={(e) => setReadOnly(e.target.checked)} />
            <span>Read-only: never accept uploads, renames or deletes on this computer</span>
          </label>
          {error && (
            <div className="alert-error" role="alert">
              {error}
            </div>
          )}
          <div className="modal-actions">
            <button type="button" className="btn" disabled={busy} onClick={() => void answer(false)}>
              Not now
            </button>
            <button type="button" className="btn btn-primary" disabled={busy} onClick={() => void answer(true)}>
              {busy ? "Connecting…" : "Contribute this computer"}
            </button>
          </div>
        </div>
      )}
    </ModalDialog>
  );
}

// ---- Contribution: this computer ----

function describeAgent(h: AgentHubStatus): string {
  switch (h.state) {
    case "connected":
      return "Connected";
    case "connecting":
      return "Connecting…";
    case "retrying":
      return `Reconnecting (attempt ${h.failures} of ${h.max_retries || "∞"})`;
    case "failed":
      return h.rejected ? "Not connected" : "Offline: gave up after repeated failures";
    default:
      return "Starting…";
  }
}

/**
 * The way out when the app's own background service holds this computer's sharing but doesn't
 * answer the window: try it again, or stop it and let this window share instead.
 */
function StuckServiceActions() {
  const [busy, setBusy] = useState<"retry" | "stop" | null>(null);
  const [error, setError] = useState<string | null>(null);

  async function act(action: "retry" | "stop") {
    if (
      action === "stop" &&
      !(await askConfirm(
        "Stop ourchive's background service?\n\nIt's sharing this computer's folders but isn't answering this window. " +
          "Stopping it disconnects them for a moment, then this window shares them until you quit ourchive. Nothing is deleted.",
        { title: "Stop the background service", confirmLabel: "Stop it" },
      ))
    )
      return;
    setBusy(action);
    setError(null);
    try {
      await clientBridge.serviceAction(action);
    } catch (err) {
      setError(errorText(err, action === "retry" ? "It still isn't answering" : "Couldn't stop it"));
    } finally {
      setBusy(null);
    }
  }

  return (
    <>
      <div style={{ display: "flex", flexWrap: "wrap", gap: 8, marginTop: 12 }}>
        <button type="button" className="btn btn-sm btn-primary" disabled={busy !== null} onClick={() => void act("retry")}>
          <RefreshCw size={13} />
          <span>{busy === "retry" ? "Trying…" : "Try again"}</span>
        </button>
        <button type="button" className="btn btn-sm" disabled={busy !== null} onClick={() => void act("stop")}>
          {busy === "stop" ? "Stopping…" : "Stop it and share from this window"}
        </button>
      </div>
      {error && (
        <div className="alert-error" role="alert" style={{ marginTop: 8 }}>
          {error}
        </div>
      )}
    </>
  );
}

/**
 * ourchive-agent, the command-line agent, starts at sign-in here (in a console window), runs beside
 * the app, or holds this computer's sharing: the app offers to take over. Nothing changes until the
 * person confirms; their shares stay as they are.
 */
function CLIAgentCard() {
  const st = useClientState();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [done, setDone] = useState<string | null>(null);
  const note = st?.platform.cli_agent;
  if (!note && !done) return null;

  async function takeOver() {
    if (
      !(await askConfirm(
        "Use the app instead of ourchive-agent?\n\nThe app ends ourchive-agent if it's running, removes its login entry " +
          "(the console window at sign-in) and starts ourchive at sign-in instead. Sharing pauses for a moment. " +
          "Your shared folders and settings stay as they are.",
        { title: "Use the app instead", confirmLabel: "Use the app" },
      ))
    )
      return;
    setBusy(true);
    setError(null);
    try {
      const res = await clientBridge.takeOverFromCLI();
      setDone(res.message || "Done.");
    } catch (err) {
      setError(errorText(err, "Couldn't take over from ourchive-agent"));
    } finally {
      setBusy(false);
    }
  }

  return (
    <section className="card" style={{ padding: "var(--sp-4)", display: "flex", flexDirection: "column", gap: 10 }}>
      <div style={{ display: "flex", gap: 10, alignItems: "center" }}>
        <Monitor size={18} strokeWidth={1.5} />
        <strong>ourchive-agent on this computer</strong>
      </div>
      <p className="page-sub" style={{ margin: 0 }}>
        {done ?? note}
      </p>
      {!done && (
        <div style={{ display: "flex", flexWrap: "wrap", gap: 8 }}>
          <button type="button" className="btn btn-sm btn-primary" disabled={busy} onClick={() => void takeOver()}>
            {busy ? "Switching…" : "Use the app instead"}
          </button>
        </div>
      )}
      {error && (
        <div className="alert-error" role="alert">
          {error}
        </div>
      )}
    </section>
  );
}

/** Shown at the top of Contribution in the client: this machine's status for the active hub. */
export function ThisComputerCard(props: { nodes: NodeView[]; onEnrolled: () => void }) {
  return (
    <>
      <CLIAgentCard />
      <ThisComputerStatus {...props} />
    </>
  );
}

function ThisComputerStatus({ nodes, onEnrolled }: { nodes: NodeView[]; onEnrolled: () => void }) {
  const st = useClientState();
  const hub = activeClientHub();
  const [name, setName] = useState("");
  const [readOnly, setReadOnly] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // Shows the form while this computer already has a (refused) connection to the hub.
  const [formOpen, setFormOpen] = useState(false);
  const [reconnect, setReconnect] = useState(true);
  // The app holds one connection per hub. It may belong to another account signed in here
  // before; null while unknown (loading, or a hub without the endpoint).
  const [ownIds, setOwnIds] = useState<Set<string> | null>(null);
  const agentNodeId = st && hub ? st.agent.find((a) => a.hub_url === hub.url)?.node_id : undefined;
  useEffect(() => {
    setOwnIds(null);
    if (!agentNodeId) return;
    let live = true;
    api
      .myHosts()
      .then((r) => live && setOwnIds(new Set(r.hosts.map((h) => h.node_id))))
      .catch(() => {});
    return () => {
      live = false;
    };
  }, [agentNodeId, nodes]);
  if (!st || !hub) return null;

  if (!st.platform.contributor) {
    // ourchive-agent holds the sharing: CLIAgentCard above already says so and offers the way out.
    if (st.platform.cli_agent) return null;
    return (
      <section className="card" style={{ padding: "var(--sp-4)" }}>
        <div style={{ display: "flex", gap: 10, alignItems: "center" }}>
          <Monitor size={18} strokeWidth={1.5} />
          <strong>This computer</strong>
        </div>
        <p className="page-sub" style={{ marginBottom: 0 }}>
          {st.platform.contributor_note || "This device can't contribute storage."}
        </p>
        {st.platform.service_stuck && <StuckServiceActions />}
      </section>
    );
  }

  const status = st.agent.find((a) => a.hub_url === hub.url);
  const otherAccount = !!status && !status.rejected && !!status.node_id && !!ownIds && !ownIds.has(status.node_id);
  const showForm = !status || formOpen;
  const hostname = st.platform.hostname ?? "";
  const match = showForm
    ? findReconnectable(nodes, name.trim() || hostname, status?.rejected === "key_mismatch" ? status.node_id : undefined)
    : null;
  const replace = match && reconnect ? match : null;
  const connecting = status?.state === "connecting";

  function openForm() {
    setName(status?.display_name ?? "");
    setReconnect(true);
    setError(null);
    setFormOpen(true);
  }

  async function contribute(e: FormEvent) {
    e.preventDefault();
    setError(null);
    setBusy(true);
    try {
      const tok = await createEnrollTokenFor(name, replace);
      await clientBridge.enrollActiveHub(tok.token, name, readOnly);
      setFormOpen(false);
      onEnrolled();
    } catch (err) {
      setError(errorText(err, "Could not connect this computer"));
    } finally {
      setBusy(false);
    }
  }

  const host = hub.url.replace(/^https?:\/\//, "");
  return (
    <section className="card" style={{ padding: "var(--sp-4)", display: "flex", flexDirection: "column", gap: 12 }}>
      <div style={{ display: "flex", gap: 10, alignItems: "center" }}>
        <Monitor size={18} strokeWidth={1.5} />
        <strong>This computer</strong>
      </div>
      {status && otherAccount && !formOpen && (
        <div className="agent-status-row">
          <span style={{ display: "flex", flexDirection: "column", gap: 2, minWidth: 0 }}>
            <span>
              {status.display_name ? <strong>{status.display_name}</strong> : "This computer"}
              {" · Contributing for another account"}
            </span>
            <span className="field-hint">
              Someone else who signed in to {hub.name} on this computer contributed it. Contribute it for your account
              instead to share your own folders.
            </span>
          </span>
          <button type="button" className="btn btn-sm btn-primary" style={{ flex: "none" }} onClick={openForm}>
            Contribute for my account
          </button>
        </div>
      )}
      {status && !otherAccount && (
        <div className="agent-status-row">
          <span style={{ display: "flex", gap: 8, alignItems: "flex-start", minWidth: 0 }}>
            <span
              className={`dot ${status.state === "connected" ? "" : status.state === "failed" ? "offline" : "paused"}`}
              style={{ marginTop: 7, flex: "none" }}
            />
            <span style={{ display: "flex", flexDirection: "column", gap: 2, minWidth: 0 }}>
              <span>
                {status.display_name ? <strong>{status.display_name}</strong> : "This computer"}
                {" · "}
                {describeAgent(status)}
              </span>
              {status.last_error && status.state !== "connected" && (
                <span className="field-hint" style={{ overflowWrap: "anywhere" }}>
                  {status.last_error}
                </span>
              )}
            </span>
          </span>
          {status.state !== "connected" && !formOpen && (
            <span style={{ display: "flex", gap: 8, flex: "none", flexWrap: "wrap" }}>
              {status.rejected && (
                <button type="button" className="btn btn-sm btn-primary" onClick={openForm}>
                  {status.rejected === "key_mismatch" ? "Reconnect this computer" : "Connect again"}
                </button>
              )}
              {/* A refused machine can't get back in by retrying; only connecting again helps. */}
              {!status.rejected && (
                <button
                  type="button"
                  className="btn btn-sm"
                  disabled={connecting}
                  onClick={() => void clientBridge.retryAgent(status.hub_url)}
                >
                  <RefreshCw size={13} strokeWidth={1.6} />
                  <span>{connecting ? "Connecting…" : "Retry now"}</span>
                </button>
              )}
              <button
                type="button"
                className="btn btn-sm btn-danger"
                onClick={() => void confirmAndRemoveAgentHub(status.hub_url, host)}
              >
                Remove hub
              </button>
            </span>
          )}
        </div>
      )}
      {showForm && (
        <form className="form-stack" onSubmit={(e) => void contribute(e)}>
          <p className="page-sub" style={{ margin: 0 }}>
            {status
              ? otherAccount
                ? `This computer will contribute to ${hub.name} for your account. The other account's machine stays registered with its folder settings, but goes offline until it's reconnected; nothing is deleted.`
                : status.rejected === "key_mismatch"
                ? `${host} has a different key for this computer. Reconnecting gives it this computer's key; the other install stops contributing.`
                : `${host} no longer has this computer. Connect it again to keep contributing.`
              : `Share folders from this computer with ${hub.name}. The app keeps the connection running in the background, even with this window closed.`}
          </p>
          <div className="field">
            <label htmlFor="this-computer-name">Machine name (optional)</label>
            <input
              id="this-computer-name"
              type="text"
              placeholder={hostname ? `Defaults to ${hostname}` : "Defaults to this computer's name"}
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
          </div>
          {match && <ReconnectChoice idPrefix="this-computer" node={match} reconnect={reconnect} onChange={setReconnect} />}
          <label style={{ display: "flex", gap: 8, alignItems: "center" }}>
            <input type="checkbox" checked={readOnly} onChange={(e) => setReadOnly(e.target.checked)} />
            <span>Read-only: never accept uploads, renames or deletes on this computer</span>
          </label>
          {error && (
            <div className="alert-error" role="alert">
              {error}
            </div>
          )}
          <div style={{ display: "flex", gap: 8 }}>
            <button type="submit" className="btn btn-primary" disabled={busy}>
              {replace ? <RefreshCw size={15} strokeWidth={1.6} /> : <Plus size={15} strokeWidth={1.6} />}
              <span>{busy ? "Connecting…" : replace ? `Reconnect ${replace.display_name}` : "Contribute this computer"}</span>
            </button>
            {formOpen && (
              <button type="button" className="btn" onClick={() => setFormOpen(false)}>
                Cancel
              </button>
            )}
          </div>
        </form>
      )}
    </section>
  );
}

// ---- Add a server (phase 5) ----

/**
 * "Add a server": a headless machine runs `ourchive-agent pair`, which prints a code and a
 * fingerprint. The app looks the code up, shows the same fingerprint, and approves it with a
 * server certificate from this identity. No token or password is typed on the server.
 */
export function AddServerDialog({
  open,
  onClose,
  onPaired,
  onUseCommand,
}: {
  open: boolean;
  onClose: () => void;
  onPaired: () => void;
  /** Falls back to the install-command dialog, for accounts without an identity. */
  onUseCommand: () => void;
}) {
  const st = useClientState();
  const hub = activeClientHub();
  const [code, setCode] = useState("");
  const [pending, setPending] = useState<PendingServer | null>(null);
  const [done, setDone] = useState<PendingServer | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    if (open) {
      setCode("");
      setPending(null);
      setDone(null);
      setError(null);
    }
  }, [open]);

  if (!hub) return null;
  const hasIdentity = hub.identity_linked && st?.identity?.state !== "none";
  const locked = st?.identity?.state === "locked";

  async function run(e: FormEvent | null, step: "lookup" | "approve") {
    e?.preventDefault();
    if (!hub) return;
    setError(null);
    setBusy(true);
    try {
      if (step === "lookup") {
        setPending(await clientBridge.lookupServer(hub.id, code.trim()));
      } else {
        setDone(await clientBridge.approveServer(hub.id, code.trim()));
        setPending(null);
        onPaired();
      }
    } catch (err) {
      setError(errorText(err, step === "lookup" ? "Could not find that code" : "Could not approve the server"));
    } finally {
      setBusy(false);
    }
  }

  return (
    <ModalDialog open={open} title="Add a server" onClose={onClose}>
      {!hasIdentity ? (
        <div className="form-stack">
          <p className="page-sub" style={{ margin: 0 }}>
            Pairing a server uses your ourchive identity: the app vouches for the server, so nothing secret is typed on
            it. Your account on {hub.name} isn&apos;t linked to an identity yet.
          </p>
          <div className="modal-actions">
            <button type="button" className="btn" onClick={onUseCommand}>
              Use an install command instead
            </button>
            <button type="button" className="btn btn-primary" onClick={() => openIdentityPanel("identity")}>
              Set up your identity
            </button>
          </div>
        </div>
      ) : done ? (
        <div className="form-stack">
          <p className="page-sub" style={{ margin: 0 }}>
            <strong>{done.name}</strong> is approved. It finishes on its own and shows up in your machines within a few
            seconds. Then start it there with <code>ourchive-agent run</code>.
          </p>
          <div className="modal-actions">
            <button type="button" className="btn btn-primary" onClick={onClose}>
              Done
            </button>
          </div>
        </div>
      ) : pending ? (
        <div className="form-stack">
          <p className="page-sub" style={{ margin: 0 }}>
            Check that the server shows this same fingerprint before approving. If it doesn&apos;t, someone else typed
            this code: don&apos;t approve it.
          </p>
          <dl className="pair-facts">
            <dt>Server</dt>
            <dd>{pending.name || "unnamed"}</dd>
            <dt>Fingerprint</dt>
            <dd className="mono">{pending.fingerprint}</dd>
          </dl>
          {error && (
            <div className="alert-error" role="alert">
              {error}
            </div>
          )}
          <div className="modal-actions">
            <button type="button" className="btn" onClick={() => setPending(null)}>
              Back
            </button>
            <button type="button" className="btn btn-primary" disabled={busy} onClick={() => void run(null, "approve")}>
              {busy ? "Approving…" : `Approve ${pending.name || "server"}`}
            </button>
          </div>
        </div>
      ) : (
        <form className="form-stack" onSubmit={(e) => void run(e, "lookup")}>
          <p className="page-sub" style={{ margin: 0 }}>
            For a NAS or another computer without the app. With the ourchive agent installed there, run:
          </p>
          <pre className="pair-command mono">ourchive-agent pair --hub {hub.url}</pre>
          <div className="field">
            <label htmlFor="pair-code">Pairing code it shows</label>
            <input
              id="pair-code"
              type="text"
              className="mono"
              required
              autoFocus
              autoComplete="off"
              spellCheck={false}
              placeholder="XXXXX-XXXXX"
              value={code}
              onChange={(e) => setCode(e.target.value.toUpperCase())}
            />
          </div>
          {locked && <p className="field-hint">Your identity is locked. Unlock it first to approve a server.</p>}
          {error && (
            <div className="alert-error" role="alert">
              {error}
            </div>
          )}
          <div className="modal-actions">
            <button type="button" className="btn" onClick={onUseCommand}>
              Use an install command instead
            </button>
            <button type="submit" className="btn btn-primary" disabled={busy || !code.trim()}>
              {busy ? "Looking up…" : "Continue"}
            </button>
          </div>
        </form>
      )}
    </ModalDialog>
  );
}

// ---- Devices (phase 5) ----

/**
 * "Your devices on <hub>": the app installs and paired servers in this identity's device list.
 * Removing one sends a new list without it; the hub ends its sessions and refuses a server's
 * tunnel. It never deletes anything on that device. Shown only for hubs linked to the identity.
 */
export function DevicesCard({ refreshKey, onChanged }: { refreshKey?: unknown; onChanged: () => void }) {
  const st = useClientState();
  const hub = activeClientHub();
  const [devices, setDevices] = useState<IdentityDevice[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState<string | null>(null);
  const unlocked = st?.identity?.state === "unlocked";
  const hubId = hub?.identity_linked ? hub.id : undefined;
  // This computer's own sharing, once it signs in with a key from the identity.
  const hostKey = st && hub ? st.agent.find((a) => a.hub_url === hub.url)?.public_key : undefined;

  useEffect(() => {
    setDevices(null);
    setError(null);
    if (!hubId || !unlocked) return;
    let live = true;
    clientBridge
      .listDevices(hubId)
      .then((r) => live && setDevices(r.devices))
      .catch((err) => live && setError(errorText(err, "Could not load your devices")));
    return () => {
      live = false;
    };
  }, [hubId, unlocked, refreshKey]);

  if (!hub || !hub.identity_linked) return null;

  async function remove(d: IdentityDevice) {
    if (!hub) return;
    const what = d.kind === "server" ? "server" : "device";
    const message =
      d.pubkey === hostKey
        ? `"${d.name || "This computer"}" is this computer's own sharing on ${hub.name}.\n\n` +
          "Removing it stops this computer sharing its folders there until you reconnect it from This computer. " +
          "Nothing on this computer is deleted."
        : `Remove ${what} "${d.name || "unnamed"}" from ${hub.name}?\n\nIt's signed out of ${hub.name}` +
          (d.kind === "server" ? " and stops sharing its folders there." : ".") +
          " Nothing on it is deleted, and you can pair or add it again later.";
    const title = d.pubkey === hostKey ? "Stop sharing from this computer?" : `Remove ${what}`;
    if (!(await askConfirm(message, { title, confirmLabel: "Remove", danger: true }))) return;
    setBusy(d.pubkey);
    setError(null);
    try {
      await clientBridge.removeDevice(hub.id, d.pubkey);
      setDevices((list) => (list ? list.filter((x) => x.pubkey !== d.pubkey) : list));
      onChanged();
    } catch (err) {
      setError(errorText(err, "Could not remove it"));
    } finally {
      setBusy(null);
    }
  }

  async function removeEverywhere(d: IdentityDevice) {
    setBusy(d.pubkey);
    setError(null);
    try {
      const found = await clientBridge.findDevice(d.name, d.kind);
      if (found.matches.length === 0) {
        setError(`No hub lists "${d.name}" any more.`);
        return;
      }
      const hubs = found.matches.map((m) => m.hub_name || m.hub_id).join(", ");
      const skipped = Object.keys(found.failed).length;
      const message =
        `Remove "${d.name || "unnamed"}" (${d.kind === "server" ? "server" : "app"}) from ${found.matches.length} hub${found.matches.length === 1 ? "" : "s"}: ${hubs}?

` +
        "Each hub knows a device by a different key, so these were matched by name; check the list is right. " +
        "It's signed out everywhere listed, and a server stops sharing there. Nothing on it is deleted." +
        (skipped ? `

${skipped} hub${skipped === 1 ? "" : "s"} couldn't be checked and won't change.` : "");
      if (!(await askConfirm(message, { title: "Remove from every hub", confirmLabel: "Remove", danger: true }))) return;
      const res = await clientBridge.removeDeviceEverywhere(
        d.name,
        d.kind,
        found.matches.map((m) => m.pubkey),
      );
      const failed = Object.keys(res.failed).length;
      if (failed) setError(`Removed from ${res.removed} hub(s); ${failed} couldn't be updated. Try again later.`);
      setDevices((list) => (list ? list.filter((x) => x.pubkey !== d.pubkey) : list));
      onChanged();
    } catch (err) {
      setError(errorText(err, "Could not remove it"));
    } finally {
      setBusy(null);
    }
  }

  return (
    <section className="card" style={{ padding: "var(--sp-4)", display: "flex", flexDirection: "column", gap: 10 }}>
      <strong>Your devices on {hub.name}</strong>
      {!unlocked ? (
        <p className="field-hint" style={{ margin: 0 }}>
          Unlock your identity to see and manage the devices and servers it vouches for here.
        </p>
      ) : devices === null && !error ? (
        <p className="field-hint" style={{ margin: 0 }}>
          Loading…
        </p>
      ) : (
        <ul className="device-list">
          {(devices ?? []).map((d) => (
            <li key={d.pubkey}>
              <span style={{ display: "flex", flexDirection: "column", minWidth: 0 }}>
                <span>
                  <strong>{d.name || "unnamed"}</strong> ·{" "}
                  {d.pubkey === hostKey ? "This computer's sharing" : d.kind === "server" ? "Server" : "App"}
                  {d.this && " · this app"}
                </span>
                <span className="field-hint mono">{d.fingerprint}</span>
              </span>
              {!d.this && (
                <span style={{ display: "flex", gap: 6, flexShrink: 0 }}>
                  <button type="button" className="btn btn-sm" disabled={busy === d.pubkey} onClick={() => void remove(d)}>
                    {busy === d.pubkey ? "Removing…" : "Remove"}
                  </button>
                  {d.pubkey !== hostKey && (
                    <button
                      type="button"
                      className="btn btn-sm"
                      disabled={busy === d.pubkey}
                      title="Remove it from every hub your identity is on, for a lost or stolen device"
                      onClick={() => void removeEverywhere(d)}
                    >
                      All hubs…
                    </button>
                  )}
                </span>
              )}
            </li>
          ))}
        </ul>
      )}
      {error && (
        <div className="alert-error" role="alert">
          {error}
        </div>
      )}
    </section>
  );
}

// ---- Banners ----

/** Client-only banners, merged into App's sticky banner stack. */
export function useClientStickyMessages(onGoToContribution?: () => void): StickyMessage[] {
  const st = useClientState();
  return useMemo(() => {
    if (!st) return [];
    const out: StickyMessage[] = [];
    const hub: ClientHub | undefined = st.hubs.find((h) => h.id === st.active_hub_id);
    if (hub?.info?.reachable && !hub.info.compatible && hub.info.error) {
      out.push({ id: `client-compat-${hub.id}`, kind: "warning", title: "Version mismatch", body: hub.info.error, dismissible: true });
    } else if (hub?.info?.compatible && hub.info.version && st.client_version && !sameVersion(hub.info.version, st.client_version)) {
      out.push({
        id: `client-version-${hub.id}-${hub.info.version}-${st.client_version}`,
        kind: "notice",
        title: "App and hub versions differ",
        body: `This app is ${formatVersion(st.client_version)} and ${hub.name} runs ${formatVersion(hub.info.version)}. They still work together; update whichever is older so they match.`,
        dismissible: true,
      });
    }
    if (st.identity?.state === "locked" && st.hubs.some((h) => h.identity_linked && !h.signed_in && !h.key_sign_in)) {
      out.push({
        id: "client-identity-locked",
        kind: "notice",
        title: "Your identity is locked",
        body: "Unlock it to sign in to your hubs with it.",
        dismissible: true,
        actionLabel: "Unlock",
        onAction: () => openIdentityPanel("identity"),
      });
    }
    for (const r of st.agent.filter((a) => a.state === "failed" && a.rejected)) {
      const hubName = st.hubs.find((h) => h.url === r.hub_url)?.name || r.hub_url.replace(/^https?:\/\//, "");
      const moved = r.rejected === "key_mismatch";
      out.push({
        id: `client-agent-refused-${r.hub_url}`,
        kind: "warning",
        title: moved ? `This computer was connected to ${hubName} again elsewhere` : `This computer was removed from ${hubName}`,
        body: moved
          ? "Another install now uses this computer's place, so this one stopped sharing. Reconnect to make this one the active one."
          : "Its shared folders are offline. Connect it again to keep sharing; nothing on this computer was deleted.",
        dismissible: true,
        ...(onGoToContribution ? { actionLabel: moved ? "Reconnect" : "Connect again", onAction: onGoToContribution } : {}),
        secondaryActionLabel: "Remove hub",
        secondaryActionDanger: true,
        onSecondaryAction: () => void confirmAndRemoveAgentHub(r.hub_url, hubName),
      });
    }
    for (const f of st.agent.filter((a) => a.state === "failed" && !a.rejected)) {
      const host = st.hubs.find((h) => h.url === f.hub_url)?.name || f.hub_url.replace(/^https?:\/\//, "");
      out.push({
        id: `client-agent-failed-${f.hub_url}`,
        kind: "error",
        title: "This computer stopped contributing",
        body: `Couldn't reach ${host} after repeated attempts.`,
        dismissible: false,
        actionLabel: "Retry",
        onAction: () => void clientBridge.retryAgent(f.hub_url),
        secondaryActionLabel: "Remove hub",
        secondaryActionDanger: true,
        onSecondaryAction: () => void confirmAndRemoveAgentHub(f.hub_url, host),
      });
    }
    return out;
  }, [st, onGoToContribution]);
}

async function confirmAndRemoveAgentHub(hubURL: string, label: string): Promise<void> {
  const ok = await askConfirm(
    `Stop this computer from connecting to ${label}? Its local hub configuration will be removed from the agent; none of your folders or files on disk will be deleted.`,
    {
      title: "Remove hub from agent",
      confirmLabel: "Remove hub",
      danger: true,
    }
  );
  if (!ok) return;
  try {
    await clientBridge.removeAgentHub(hubURL);
  } catch {
    // State updates via long-poll; errors are surfaced if the hub remains.
  }
}
