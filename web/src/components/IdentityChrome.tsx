/**
 * IdentityChrome — the app-only identity UI (identity design phase 3): create or restore an
 * identity, unlock it, the "keep unlocked on this device?" question, the join prompt for invites,
 * backups and the backup guide, and identity preferences.
 *
 * Only the desktop-client build renders these (ClientRoot mounts <IdentityLayer />). The identity
 * password never leaves the app: everything here talks to the app's own /_client bridge.
 */
import { FormEvent, ReactNode, useEffect, useId, useMemo, useRef, useState } from "react";
import { Eye, EyeOff, KeyRound } from "lucide-react";
import {
  ClientIdentity,
  CreatedIdentity,
  JoinChoice,
  JoinPreview,
  bytesToBase64,
  identityBridge,
  useClientState,
} from "../platform";
import { ModalDialog } from "./ModalDialog";

function errorText(err: unknown, fallback: string) {
  return err instanceof Error ? err.message : fallback;
}

// ---- Opening the dialogs from anywhere in the client UI ----

type IdentityPanel = "identity" | "join";
const OPEN_EVENT = "ourchive:identity-open";

/** Opens the identity dialog (or the join prompt) from any component. */
export function openIdentityPanel(panel: IdentityPanel = "identity") {
  window.dispatchEvent(new CustomEvent<IdentityPanel>(OPEN_EVENT, { detail: panel }));
}

/** Everything identity-related that floats above the app: mounted once by ClientRoot. */
export function IdentityLayer() {
  const st = useClientState();
  const ident = st?.identity;
  const [panel, setPanel] = useState<IdentityPanel | null>(null);
  // <dialog> also fires "close" when we switch panels programmatically, so each dialog only
  // clears the panel if it is still the one showing.
  const panelRef = useRef(panel);
  panelRef.current = panel;
  // The "keep unlocked?" question waits until a create or restore wizard is finished, so it never
  // covers the recovery phrase (the flow is: password, backup, then keep-unlocked).
  const [wizardActive, setWizardActive] = useState(false);

  useEffect(() => {
    const onOpen = (e: Event) => setPanel((e as CustomEvent<IdentityPanel>).detail);
    window.addEventListener(OPEN_EVENT, onOpen);
    return () => window.removeEventListener(OPEN_EVENT, onOpen);
  }, []);

  // An ourchive://join link (or a paste elsewhere) opens the join prompt.
  const pendingAt = st?.pending_join?.received_at;
  useEffect(() => {
    if (pendingAt) setPanel("join");
  }, [pendingAt]);

  if (!ident) return null;
  return (
    <>
      <ModalDialog
        open={panel === "identity"}
        title="Your ourchive identity"
        onClose={() => {
          setWizardActive(false);
          if (panelRef.current === "identity") setPanel(null);
        }}
      >
        {panel === "identity" && <IdentityPanelBody ident={ident} onJoin={() => setPanel("join")} onWizard={setWizardActive} />}
      </ModalDialog>
      <ModalDialog
        open={panel === "join"}
        title="Join a hub"
        onClose={() => {
          if (panelRef.current !== "join") return;
          setPanel(null);
          if (st?.pending_join) void identityBridge.joinCancel().catch(() => {});
        }}
      >
        {panel === "join" && (
          <JoinFlow ident={ident} hasPending={Boolean(st?.pending_join)} onSetUp={() => setPanel("identity")} onDone={() => setPanel(null)} />
        )}
      </ModalDialog>
      {!wizardActive && <KeepUnlockedPrompt ident={ident} />}
    </>
  );
}

// ---- Small shared pieces ----

/** A password field with an accessible show/hide toggle. */
function PasswordField({
  id,
  label,
  value,
  onChange,
  autoComplete,
  hint,
  minLength,
  autoFocus,
}: {
  id: string;
  label: string;
  value: string;
  onChange: (v: string) => void;
  autoComplete: "new-password" | "current-password";
  hint?: string;
  minLength?: number;
  autoFocus?: boolean;
}) {
  const [shown, setShown] = useState(false);
  const hintId = `${id}-hint`;
  return (
    <div className="field">
      <label htmlFor={id}>{label}</label>
      {hint && (
        <span id={hintId} className="field-hint">
          {hint}
        </span>
      )}
      <div className="password-row">
        <input
          id={id}
          name={id}
          type={shown ? "text" : "password"}
          autoComplete={autoComplete}
          required
          minLength={minLength}
          autoFocus={autoFocus}
          aria-describedby={hint ? hintId : undefined}
          value={value}
          onChange={(e) => onChange(e.target.value)}
        />
        <button
          type="button"
          className="btn btn-sm"
          aria-pressed={shown}
          aria-label={shown ? "Hide password" : "Show password"}
          onClick={() => setShown((v) => !v)}
        >
          {shown ? <EyeOff size={14} /> : <Eye size={14} />}
        </button>
      </div>
    </div>
  );
}

function ErrorBox({ error }: { error: string | null }) {
  if (!error) return null;
  return (
    <div className="alert-error" role="alert">
      {error}
    </div>
  );
}

/** A heading that takes focus when it appears, for wizard steps. */
function StepHeading({ children }: { children: ReactNode }) {
  const ref = useRef<HTMLHeadingElement>(null);
  useEffect(() => ref.current?.focus(), []);
  return (
    <h3 ref={ref} tabIndex={-1} className="section-title identity-step-title">
      {children}
    </h3>
  );
}

function ProfileInputs({
  idPrefix,
  name,
  email,
  onName,
  onEmail,
}: {
  idPrefix: string;
  name: string;
  email: string;
  onName: (v: string) => void;
  onEmail: (v: string) => void;
}) {
  return (
    <>
      <div className="field">
        <label htmlFor={`${idPrefix}-name`}>Display name</label>
        <input id={`${idPrefix}-name`} name="name" type="text" autoComplete="name" required maxLength={128} value={name} onChange={(e) => onName(e.target.value)} />
      </div>
      <div className="field">
        <label htmlFor={`${idPrefix}-email`}>Email</label>
        <span id={`${idPrefix}-email-hint`} className="field-hint">
          Hubs use it as your login. It's only sent to hubs you join.
        </span>
        <input
          id={`${idPrefix}-email`}
          name="email"
          type="email"
          autoComplete="email"
          spellCheck={false}
          required
          aria-describedby={`${idPrefix}-email-hint`}
          value={email}
          onChange={(e) => onEmail(e.target.value)}
        />
      </div>
    </>
  );
}

/** Password-plus-secret-key vs password-only, plus the optional phrase passphrase. */
function ProtectionInputs({
  idPrefix,
  password,
  onPassword,
  useSecretKey,
  onUseSecretKey,
  passphrase,
  onPassphrase,
}: {
  idPrefix: string;
  password: string;
  onPassword: (v: string) => void;
  useSecretKey: boolean;
  onUseSecretKey: (v: boolean) => void;
  passphrase: string;
  onPassphrase: (v: string) => void;
}) {
  return (
    <>
      <PasswordField
        id={`${idPrefix}-password`}
        label="Identity password"
        autoComplete="new-password"
        hint={useSecretKey ? "Stays in this app. No hub ever sees it." : "At least 12 characters. Stays in this app; no hub ever sees it."}
        minLength={useSecretKey ? 1 : 12}
        value={password}
        onChange={onPassword}
      />
      <fieldset className="choice-list">
        <legend>Backup file protection</legend>
        <label>
          <input type="radio" name={`${idPrefix}-mode`} checked={useSecretKey} onChange={() => onUseSecretKey(true)} />
          <span>
            <strong>Password and a secret key</strong> (recommended). The app shows a printable key once; a copy of
            your backup file is useless without it.
          </span>
        </label>
        <label>
          <input type="radio" name={`${idPrefix}-mode`} checked={!useSecretKey} onChange={() => onUseSecretKey(false)} />
          <span>
            <strong>Password only.</strong> Anyone who gets a copy of your backup file can try to guess the password.
          </span>
        </label>
      </fieldset>
      <details className="identity-details">
        <summary>Recovery phrase passphrase (optional)</summary>
        <div className="field">
          <label htmlFor={`${idPrefix}-passphrase`}>Passphrase</label>
          <span id={`${idPrefix}-passphrase-hint`} className="field-hint">
            Added to your 24 words. Without it the words alone restore a different, empty identity. Forget it and the
            words can't bring yours back.
          </span>
          <input
            id={`${idPrefix}-passphrase`}
            type="text"
            autoComplete="off"
            spellCheck={false}
            aria-describedby={`${idPrefix}-passphrase-hint`}
            value={passphrase}
            onChange={(e) => onPassphrase(e.target.value)}
          />
        </div>
      </details>
    </>
  );
}

// ---- The identity dialog ----

function IdentityPanelBody({
  ident,
  onJoin,
  onWizard,
}: {
  ident: ClientIdentity;
  onJoin: () => void;
  onWizard: (active: boolean) => void;
}) {
  const [flow, setFlow] = useState<"menu" | "create" | "restore-file" | "restore-phrase">("menu");
  useEffect(() => onWizard(flow !== "menu"), [flow, onWizard]);
  // Keep showing the new phrase after the state flips to "unlocked".
  if (flow === "create") return <CreateWizard onDone={() => setFlow("menu")} />;
  if (flow === "restore-file") return <RestoreFileForm onCancel={() => setFlow("menu")} />;
  if (flow === "restore-phrase") return <RestorePhraseForm onCancel={() => setFlow("menu")} onDone={() => setFlow("menu")} />;

  if (ident.state === "none") {
    return (
      <div className="form-stack">
        <p className="page-sub" style={{ marginTop: 0 }}>
          One identity works on every hub you join: paste an invite, confirm, and you're in. Its password and keys stay
          on your devices.
        </p>
        <div className="identity-choices">
          <button type="button" className="btn btn-primary" onClick={() => setFlow("create")}>
            Create an identity
          </button>
          <button type="button" className="btn" onClick={() => setFlow("restore-file")}>
            Restore from a backup file
          </button>
          <button type="button" className="btn" onClick={() => setFlow("restore-phrase")}>
            Restore from your 24 words
          </button>
        </div>
      </div>
    );
  }
  if (ident.state === "locked") return <UnlockForm ident={ident} />;
  return <IdentityOverview ident={ident} onJoin={onJoin} />;
}

function UnlockForm({ ident, onUnlocked }: { ident: ClientIdentity; onUnlocked?: () => void }) {
  const [password, setPassword] = useState("");
  const [secretKey, setSecretKey] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const needsKey = ident.mode === "password+secret";

  async function submit(e: FormEvent) {
    e.preventDefault();
    setError(null);
    setBusy(true);
    try {
      await identityBridge.unlock(password, needsKey ? secretKey : "");
      setPassword("");
      onUnlocked?.();
    } catch (err) {
      setError(errorText(err, "Couldn't unlock"));
    } finally {
      setBusy(false);
    }
  }

  return (
    <form className="form-stack" onSubmit={(e) => void submit(e)} aria-label="Unlock your identity">
      <p className="page-sub" style={{ marginTop: 0 }}>
        Your identity is locked on this device. Unlock it to join hubs and sign in with it.
      </p>
      {/* A hidden username helps password managers file the identity password under the right entry. */}
      <input type="text" name="username" autoComplete="username" value="ourchive-identity" readOnly hidden />
      <PasswordField id="unlock-password" label="Identity password" autoComplete="current-password" autoFocus value={password} onChange={setPassword} />
      {needsKey && (
        <div className="field">
          <label htmlFor="unlock-secret-key">Secret key</label>
          <input
            id="unlock-secret-key"
            type="text"
            className="mono"
            autoComplete="off"
            spellCheck={false}
            autoCapitalize="characters"
            required
            placeholder="XXXXX-XXXXX-XXXXX-XXXXX-XXXXX-X"
            value={secretKey}
            onChange={(e) => setSecretKey(e.target.value)}
          />
        </div>
      )}
      <ErrorBox error={error} />
      <div className="modal-actions">
        <button type="submit" className="btn btn-primary" disabled={busy}>
          {busy ? "Unlocking…" : "Unlock"}
        </button>
      </div>
    </form>
  );
}

function pickConfirmPositions(): number[] {
  const set = new Set<number>();
  const buf = new Uint32Array(8);
  crypto.getRandomValues(buf);
  for (const n of buf) {
    set.add(n % 24);
    if (set.size === 3) break;
  }
  while (set.size < 3) set.add(set.size * 7);
  return [...set].sort((a, b) => a - b);
}

function CreateWizard({ onDone }: { onDone: () => void }) {
  const [step, setStep] = useState<"profile" | "protect" | "phrase" | "confirm">("profile");
  const [name, setName] = useState("");
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [useSecretKey, setUseSecretKey] = useState(true);
  const [passphrase, setPassphrase] = useState("");
  const [created, setCreated] = useState<CreatedIdentity | null>(null);
  const [wroteDown, setWroteDown] = useState(false);
  const [answers, setAnswers] = useState<Record<number, string>>({});
  const positions = useMemo(pickConfirmPositions, []);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const words = created?.phrase?.split(" ") ?? [];

  async function create(e: FormEvent) {
    e.preventDefault();
    setError(null);
    setBusy(true);
    try {
      setCreated(await identityBridge.create({ display_name: name, email, password, use_secret_key: useSecretKey, passphrase }));
      setPassword("");
      setStep("phrase");
    } catch (err) {
      setError(errorText(err, "Couldn't create your identity"));
    } finally {
      setBusy(false);
    }
  }

  function confirm(e: FormEvent) {
    e.preventDefault();
    const wrong = positions.filter((p) => (answers[p] ?? "").trim().toLowerCase() !== words[p]);
    if (wrong.length > 0) {
      setError(`Word ${wrong[0] + 1} doesn't match. Check what you wrote down.`);
      return;
    }
    setError(null);
    onDone();
  }

  if (step === "profile") {
    return (
      <form className="form-stack" onSubmit={(e) => { e.preventDefault(); setStep("protect"); }} aria-label="Your profile">
        <StepHeading>Step 1 of 3: your profile</StepHeading>
        <p className="field-hint">This is what hubs see when you join them with your profile. You can use different details for any one hub.</p>
        <ProfileInputs idPrefix="create" name={name} email={email} onName={setName} onEmail={setEmail} />
        <div className="modal-actions">
          <button type="button" className="btn" onClick={onDone}>
            Cancel
          </button>
          <button type="submit" className="btn btn-primary">
            Next: protect it
          </button>
        </div>
      </form>
    );
  }
  if (step === "protect") {
    return (
      <form className="form-stack" onSubmit={(e) => void create(e)} aria-label="Protect your identity">
        <StepHeading>Step 2 of 3: protect it</StepHeading>
        <ProtectionInputs
          idPrefix="create"
          password={password}
          onPassword={setPassword}
          useSecretKey={useSecretKey}
          onUseSecretKey={setUseSecretKey}
          passphrase={passphrase}
          onPassphrase={setPassphrase}
        />
        <ErrorBox error={error} />
        <div className="modal-actions">
          <button type="button" className="btn" onClick={() => setStep("profile")}>
            Back
          </button>
          <button type="submit" className="btn btn-primary" disabled={busy}>
            {busy ? "Creating…" : "Create identity"}
          </button>
        </div>
      </form>
    );
  }
  if (step === "phrase") {
    return (
      <div className="form-stack">
        <StepHeading>Step 3 of 3: write down your recovery phrase</StepHeading>
        <p className="page-sub" style={{ marginTop: 0 }}>
          These 24 words <strong>are</strong> your identity. Anyone who reads them can become you{passphrase ? " (if they also have your passphrase)" : ""}.
          They're shown once: write them on paper, in order.
        </p>
        <ol className="phrase-grid mono">
          {words.map((w, i) => (
            <li key={i}>{w}</li>
          ))}
        </ol>
        {created?.secret_key && (
          <div className="identity-secret">
            <span className="field-hint">Secret key for your backup file. Print it or write it down; it's shown once too.</span>
            <code className="mono">{created.secret_key}</code>
          </div>
        )}
        <BackupGuide />
        <label className="inline-check">
          <input type="checkbox" checked={wroteDown} onChange={(e) => setWroteDown(e.target.checked)} />
          <span>I wrote down the 24 words{created?.secret_key ? " and the secret key" : ""}</span>
        </label>
        <div className="modal-actions">
          <button type="button" className="btn btn-primary" disabled={!wroteDown} onClick={() => setStep("confirm")}>
            Next: check the words
          </button>
        </div>
      </div>
    );
  }
  return (
    <form className="form-stack" onSubmit={confirm} aria-label="Check your recovery phrase">
      <StepHeading>Check your recovery phrase</StepHeading>
      <p className="field-hint">Type these words from what you wrote down.</p>
      {positions.map((p) => (
        <div className="field" key={p}>
          <label htmlFor={`confirm-word-${p}`}>Word {p + 1}</label>
          <input
            id={`confirm-word-${p}`}
            type="text"
            className="mono"
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            required
            value={answers[p] ?? ""}
            onChange={(e) => setAnswers((a) => ({ ...a, [p]: e.target.value }))}
          />
        </div>
      ))}
      <ErrorBox error={error} />
      <div className="modal-actions">
        <button type="button" className="btn" onClick={() => setStep("phrase")}>
          Show the words again
        </button>
        <button type="submit" className="btn btn-primary">
          Done
        </button>
      </div>
    </form>
  );
}

function RestoreFileForm({ onCancel }: { onCancel: () => void }) {
  const [file, setFile] = useState<File | null>(null);
  const [password, setPassword] = useState("");
  const [secretKey, setSecretKey] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const fileId = useId();

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (!file) return;
    setError(null);
    setBusy(true);
    try {
      const bytes = new Uint8Array(await file.arrayBuffer());
      await identityBridge.restoreFile(bytesToBase64(bytes), password, secretKey);
      setPassword("");
    } catch (err) {
      setError(errorText(err, "Couldn't restore from this file"));
    } finally {
      setBusy(false);
    }
  }

  return (
    <form className="form-stack" onSubmit={(e) => void submit(e)} aria-label="Restore from a backup file">
      <StepHeading>Restore from a backup file</StepHeading>
      <p className="field-hint">Your hubs come back with it, and each hub is told about this device.</p>
      <div className="field">
        <label htmlFor={fileId}>Backup file (identity.ourchive)</label>
        <input id={fileId} type="file" accept=".ourchive" required onChange={(e) => setFile(e.target.files?.[0] ?? null)} />
      </div>
      <PasswordField id="restore-file-password" label="Identity password" autoComplete="current-password" value={password} onChange={setPassword} />
      <div className="field">
        <label htmlFor="restore-file-key">Secret key (if your file has one)</label>
        <input
          id="restore-file-key"
          type="text"
          className="mono"
          autoComplete="off"
          spellCheck={false}
          autoCapitalize="characters"
          value={secretKey}
          onChange={(e) => setSecretKey(e.target.value)}
        />
      </div>
      <ErrorBox error={error} />
      <div className="modal-actions">
        <button type="button" className="btn" onClick={onCancel}>
          Back
        </button>
        <button type="submit" className="btn btn-primary" disabled={busy || !file}>
          {busy ? "Restoring…" : "Restore identity"}
        </button>
      </div>
    </form>
  );
}

function RestorePhraseForm({ onCancel, onDone }: { onCancel: () => void; onDone: () => void }) {
  const [phrase, setPhrase] = useState("");
  const [name, setName] = useState("");
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [useSecretKey, setUseSecretKey] = useState(true);
  const [passphrase, setPassphrase] = useState("");
  const [created, setCreated] = useState<CreatedIdentity | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setError(null);
    setBusy(true);
    try {
      const res = await identityBridge.restorePhrase({ phrase, display_name: name, email, password, use_secret_key: useSecretKey, passphrase });
      setPassword("");
      setPhrase("");
      if (res.secret_key) setCreated(res);
      else onDone();
    } catch (err) {
      setError(errorText(err, "Couldn't restore from these words"));
    } finally {
      setBusy(false);
    }
  }

  if (created?.secret_key) {
    return (
      <div className="form-stack">
        <StepHeading>Identity restored</StepHeading>
        <div className="identity-secret">
          <span className="field-hint">New secret key for your backup file. Write it down; it's shown once.</span>
          <code className="mono">{created.secret_key}</code>
        </div>
        <div className="modal-actions">
          <button type="button" className="btn btn-primary" onClick={onDone}>
            Done
          </button>
        </div>
      </div>
    );
  }

  return (
    <form className="form-stack" onSubmit={(e) => void submit(e)} aria-label="Restore from your recovery phrase">
      <StepHeading>Restore from your 24 words</StepHeading>
      <div className="alert-warning" role="note">
        The words bring back your keys but not your list of hubs. Add your hubs again afterwards: the app finds your
        account on each and signs you in, and your other devices and servers stay on it.
      </div>
      <div className="field">
        <label htmlFor="restore-phrase">Recovery phrase</label>
        <textarea
          id="restore-phrase"
          className="mono"
          rows={4}
          required
          autoComplete="off"
          autoCapitalize="none"
          spellCheck={false}
          value={phrase}
          onChange={(e) => setPhrase(e.target.value)}
        />
      </div>
      <ProfileInputs idPrefix="restore" name={name} email={email} onName={setName} onEmail={setEmail} />
      <ProtectionInputs
        idPrefix="restore"
        password={password}
        onPassword={setPassword}
        useSecretKey={useSecretKey}
        onUseSecretKey={setUseSecretKey}
        passphrase={passphrase}
        onPassphrase={setPassphrase}
      />
      <ErrorBox error={error} />
      <div className="modal-actions">
        <button type="button" className="btn" onClick={onCancel}>
          Back
        </button>
        <button type="submit" className="btn btn-primary" disabled={busy}>
          {busy ? "Restoring…" : "Restore identity"}
        </button>
      </div>
    </form>
  );
}

function IdentityOverview({ ident, onJoin }: { ident: ClientIdentity; onJoin: () => void }) {
  const [editing, setEditing] = useState(false);
  const [name, setName] = useState(ident.profile?.display_name ?? "");
  const [email, setEmail] = useState(ident.profile?.email ?? "");
  const [saved, setSaved] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function run(fn: () => Promise<unknown>) {
    setError(null);
    setBusy(true);
    try {
      await fn();
    } catch (err) {
      setError(errorText(err, "Something went wrong"));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="form-stack">
      {ident.notice && (
        <div className="alert-warning" role="status">
          {ident.notice}
        </div>
      )}

      <section className="identity-section" aria-labelledby="id-profile-title">
        <h3 id="id-profile-title" className="section-title">
          Profile
        </h3>
        {editing ? (
          <form
            className="form-stack"
            onSubmit={(e) => {
              e.preventDefault();
              void run(async () => {
                await identityBridge.updateProfile({ display_name: name, email });
                setEditing(false);
              });
            }}
          >
            <ProfileInputs idPrefix="edit" name={name} email={email} onName={setName} onEmail={setEmail} />
            <p className="field-hint">Hubs you already joined keep what they were sent.</p>
            <div className="modal-actions">
              <button type="button" className="btn" onClick={() => setEditing(false)}>
                Cancel
              </button>
              <button type="submit" className="btn btn-primary" disabled={busy}>
                Save profile
              </button>
            </div>
          </form>
        ) : (
          <div className="identity-row">
            <span>
              <strong>{ident.profile?.display_name}</strong> <span className="muted">{ident.profile?.email}</span>
            </span>
            <button type="button" className="btn btn-sm" onClick={() => setEditing(true)}>
              Edit
            </button>
          </div>
        )}
      </section>

      <section className="identity-section" aria-labelledby="id-hubs-title">
        <h3 id="id-hubs-title" className="section-title">
          Hubs
        </h3>
        {ident.hubs.length === 0 ? (
          <p className="field-hint">Not on any hub yet.</p>
        ) : (
          <ul className="identity-list">
            {ident.hubs.map((h) => (
              <li key={h.hub_id}>
                <span>{h.name || h.url}</span>
                <span className="muted mono">{h.url.replace(/^https?:\/\//, "")}</span>
                {h.separate_profile && <span className="muted">separate profile</span>}
              </li>
            ))}
          </ul>
        )}
        <div>
          <button type="button" className="btn btn-sm" onClick={onJoin}>
            Join a hub with an invite
          </button>
        </div>
      </section>

      <section className="identity-section" aria-labelledby="id-backup-title">
        <h3 id="id-backup-title" className="section-title">
          Backups
        </h3>
        <p className="field-hint">
          Your backup file is protected by your identity password{ident.mode === "password+secret" ? " and secret key" : ""}. Keep a
          copy somewhere other than this computer.
        </p>
        <div>
          <button
            type="button"
            className="btn btn-sm"
            disabled={busy}
            onClick={() =>
              void run(async () => {
                const res = await identityBridge.exportFile();
                setSaved(res.saved ? `Saved to ${res.path}` : null);
              })
            }
          >
            Save a backup file…
          </button>
        </div>
        {saved && (
          <p className="field-hint" role="status">
            {saved}
          </p>
        )}
        <BackupGuide />
      </section>

      <section className="identity-section" aria-labelledby="id-device-title">
        <h3 id="id-device-title" className="section-title">
          This device ({ident.device_name})
        </h3>
        {ident.secure_store ? (
          <label className="inline-check">
            <input
              type="checkbox"
              {...({ switch: "" } as Record<string, string>)}
              checked={ident.keep_unlocked}
              disabled={busy}
              onChange={(e) => void run(() => identityBridge.keepUnlocked(e.target.checked))}
            />
            <span>Keep unlocked on this device (the key goes in the Windows secure store)</span>
          </label>
        ) : (
          <p className="field-hint">This computer can't keep your identity unlocked yet, so the app asks for your password each time it starts.</p>
        )}
        <fieldset className="choice-list">
          <legend>When you join a hub</legend>
          {(
            [
              ["ask", "Ask each time"],
              ["profile", "Use my profile"],
              ["separate", "Ask for separate details"],
            ] as [JoinChoice, string][]
          ).map(([value, label]) => (
            <label key={value}>
              <input
                type="radio"
                name="pref-join"
                checked={ident.preferences.join_identity === value}
                disabled={busy}
                onChange={() => void run(() => identityBridge.setPreference("join.identity", value))}
              />
              <span>{label}</span>
            </label>
          ))}
        </fieldset>
        {ident.preferences_path && (
          <p className="field-hint">
            These settings are also in <span className="mono">{ident.preferences_path}</span>; edit either.
          </p>
        )}
        <div>
          <button type="button" className="btn btn-sm" disabled={busy} onClick={() => void run(() => identityBridge.lock())}>
            Lock now
          </button>
        </div>
      </section>
      <ErrorBox error={error} />
    </div>
  );
}

/** Where to keep backups (D6). */
function BackupGuide() {
  return (
    <details className="identity-details">
      <summary>Where to keep your backups</summary>
      <ul className="identity-guide">
        <li>
          <strong>Paper</strong> for the 24 words: two copies in different places you control. Never a photo or a note
          on your phone.
        </li>
        <li>
          <strong>USB drive</strong> for the backup file, kept away from this computer.
        </li>
        <li>
          <strong>A cloud folder or your own server</strong> for the backup file is fine: it's encrypted. Keep the
          secret key and the words out of that same place.
        </li>
        <li>
          <strong>A private Git repository</strong> works for the file too. Never put the words or the secret key in
          it.
        </li>
        <li>Keep the password, the secret key and the 24 words apart: together, any of them is enough to become you.</li>
      </ul>
    </details>
  );
}

// ---- Keep unlocked? (D7) ----

function KeepUnlockedPrompt({ ident }: { ident: ClientIdentity }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const open = ident.state === "unlocked" && ident.secure_store && ident.preferences.keep_unlocked === "ask";

  async function answer(keep: boolean) {
    setError(null);
    setBusy(true);
    try {
      await identityBridge.keepUnlocked(keep);
    } catch (err) {
      setError(errorText(err, "Couldn't save your answer"));
    } finally {
      setBusy(false);
    }
  }

  return (
    <ModalDialog open={open} title="Keep your identity unlocked on this device?" onClose={() => {}}>
      <div className="form-stack">
        <p className="page-sub" style={{ marginTop: 0 }}>
          If yes, the app keeps the key to your identity in this computer's secure store and won't ask for your password
          when it starts. Anyone who can sign in to this Windows account could then use your identity.
        </p>
        <p className="field-hint">You can change this later in your identity settings or in preferences.toml.</p>
        <ErrorBox error={error} />
        <div className="modal-actions">
          <button type="button" className="btn" disabled={busy} onClick={() => void answer(false)}>
            Ask for my password each time
          </button>
          <button type="button" className="btn btn-primary" disabled={busy} onClick={() => void answer(true)}>
            Keep unlocked on this device
          </button>
        </div>
      </div>
    </ModalDialog>
  );
}

// ---- Join prompt (§8.4, D8) ----

function JoinFlow({
  ident,
  hasPending,
  onSetUp,
  onDone,
}: {
  ident: ClientIdentity;
  hasPending: boolean;
  onSetUp: () => void;
  onDone: () => void;
}) {
  const [input, setInput] = useState("");
  const [hub, setHub] = useState("");
  const [preview, setPreview] = useState<JoinPreview | null>(null);
  const [choice, setChoice] = useState<"profile" | "separate">("profile");
  const [remember, setRemember] = useState(false);
  const [sepName, setSepName] = useState("");
  const [sepEmail, setSepEmail] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const looksLikeLink = /^\s*(https?:|ourchive:)/i.test(input);

  async function loadPreview(fromInput: boolean) {
    setError(null);
    setBusy(true);
    try {
      const res = await identityBridge.joinPreview(fromInput ? input : "", fromInput ? hub : "");
      setPreview(res.preview);
      if (res.remembered === "separate") setChoice("separate");
      if (res.remembered !== "ask") setRemember(true);
    } catch (err) {
      setError(errorText(err, "Couldn't check this invite"));
    } finally {
      setBusy(false);
    }
  }

  // An invite from an ourchive://join link is already waiting: preview it straight away.
  useEffect(() => {
    if (hasPending && ident.state === "unlocked" && !preview) void loadPreview(false);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [hasPending, ident.state]);

  if (ident.state === "none") {
    return (
      <div className="form-stack">
        <p className="page-sub" style={{ marginTop: 0 }}>
          Joining with an invite needs an ourchive identity on this device. It takes a minute and works for every hub
          you join later.
        </p>
        <div className="modal-actions">
          <button type="button" className="btn btn-primary" onClick={onSetUp}>
            Set up your identity
          </button>
        </div>
      </div>
    );
  }
  if (ident.state === "locked") return <UnlockForm ident={ident} />;

  async function join(e: FormEvent) {
    e.preventDefault();
    setError(null);
    setBusy(true);
    try {
      await identityBridge.join(choice, choice === "separate" ? { display_name: sepName, email: sepEmail } : null, remember);
      onDone();
    } catch (err) {
      setError(errorText(err, "Couldn't join this hub"));
    } finally {
      setBusy(false);
    }
  }

  if (!preview) {
    return (
      <form className="form-stack" onSubmit={(e) => { e.preventDefault(); void loadPreview(true); }} aria-label="Paste an invite">
        <div className="field">
          <label htmlFor="join-input">Invite link or code</label>
          <span id="join-input-hint" className="field-hint">
            Paste the link you were sent, like https://hub.example/join#…
          </span>
          <input
            id="join-input"
            type="text"
            className="mono"
            autoComplete="off"
            spellCheck={false}
            required
            autoFocus
            aria-describedby="join-input-hint"
            value={input}
            onChange={(e) => setInput(e.target.value)}
          />
        </div>
        {input.trim() !== "" && !looksLikeLink && (
          <div className="field">
            <label htmlFor="join-hub">Hub address</label>
            <input
              id="join-hub"
              type="text"
              className="mono"
              autoComplete="url"
              spellCheck={false}
              required
              placeholder="archive.example.com"
              value={hub}
              onChange={(e) => setHub(e.target.value)}
            />
          </div>
        )}
        <ErrorBox error={error} />
        <div className="modal-actions">
          <button type="submit" className="btn btn-primary" disabled={busy}>
            {busy ? "Checking…" : "Check invite"}
          </button>
        </div>
      </form>
    );
  }

  if (preview.member) {
    return (
      <div className="form-stack">
        <p className="page-sub" style={{ marginTop: 0 }}>
          Your identity is already on <strong>{preview.hub_name || preview.hub_url}</strong>.
        </p>
        <div className="modal-actions">
          <button type="button" className="btn btn-primary" onClick={() => { void identityBridge.joinCancel(); onDone(); }}>
            Close
          </button>
        </div>
      </div>
    );
  }

  const sent = choice === "profile" ? preview.profile : { display_name: sepName, email: sepEmail };
  return (
    <form className="form-stack" onSubmit={(e) => void join(e)} aria-label="Confirm joining">
      <p className="page-sub" style={{ marginTop: 0 }}>
        <KeyRound size={14} aria-hidden="true" /> Join <strong>{preview.hub_name || "this hub"}</strong>{" "}
        <span className="mono muted">{preview.hub_url.replace(/^https?:\/\//, "")}</span>?
      </p>
      <fieldset className="choice-list">
        <legend>What this hub gets</legend>
        <label>
          <input type="radio" name="join-choice" checked={choice === "profile"} onChange={() => setChoice("profile")} />
          <span>
            <strong>Join with your profile</strong>: {preview.profile.display_name}, {preview.profile.email}
          </span>
        </label>
        <label>
          <input type="radio" name="join-choice" checked={choice === "separate"} onChange={() => setChoice("separate")} />
          <span>
            <strong>Use a separate identity for this hub</strong>: different details only this hub sees
          </span>
        </label>
      </fieldset>
      {choice === "separate" && <ProfileInputs idPrefix="join-sep" name={sepName} email={sepEmail} onName={setSepName} onEmail={setSepEmail} />}
      <p className="field-hint">
        The hub will receive {sent.display_name ? <strong>{sent.display_name}</strong> : "a display name"},{" "}
        {sent.email ? <strong>{sent.email}</strong> : "an email address"} and a key made only for this hub. Your
        password and your other hubs stay private.
      </p>
      <label className="inline-check">
        <input type="checkbox" checked={remember} onChange={(e) => setRemember(e.target.checked)} />
        <span>Remember my choice</span>
      </label>
      <ErrorBox error={error} />
      <div className="modal-actions">
        <button type="button" className="btn" disabled={busy} onClick={() => setPreview(null)}>
          Back
        </button>
        <button type="submit" className="btn btn-primary" disabled={busy}>
          {busy ? "Joining…" : "Join hub"}
        </button>
      </div>
    </form>
  );
}
