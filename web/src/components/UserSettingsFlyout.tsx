/**
 * UserSettingsFlyout — Top-right user settings popover containing account identity,
 * theme switcher, animated gradient button toggle, transfer mode readout, password rotation,
 * sign-out-all-devices, and sign-out.
 */
import { FormEvent, useCallback, useEffect, useRef, useState } from "react";
import { Check, ChevronDown, Fingerprint, KeyRound, LogOut, Pencil, Plus, Radio, Settings, Trash2 } from "lucide-react";
import { AccountIdentity, api, PublicNetworkConfig, User } from "../api";
import {
  forgetPasskeyUsed,
  getPasskeyCapabilities,
  registerNewPasskey,
  StoredPasskeyCredential,
  syncAcceptedCredentials,
  syncCurrentUserDetails,
} from "../passkeys";
import {
  activeClientHub,
  clientBridge,
  formatVersion,
  hubOrigin,
  isClient,
  openExternal,
  sameVersion,
  useClientState,
} from "../platform";
import { ModalDialog } from "./ModalDialog";
import { useFitToViewport } from "./useFitToViewport";
import { askConfirm, askText } from "./Dialogs";

interface UserSettingsFlyoutProps {
  user: User;
  /** The hub's version from /api/hub, when known. */
  hubVersion?: string;
  scheme: "dark" | "light";
  onChangeScheme: (next: "dark" | "light") => void;
  btnMotion: boolean;
  onChangeBtnMotion: (next: boolean) => void;
  netConfig: PublicNetworkConfig | null;
  onLogout: () => Promise<void>;
}

export function UserSettingsFlyout({
  user,
  scheme,
  onChangeScheme,
  btnMotion,
  onChangeBtnMotion,
  netConfig,
  onLogout,
  hubVersion,
}: UserSettingsFlyoutProps) {
  const clientVersion = useClientState()?.client_version;
  const versionsDiffer = isClient && !!clientVersion && !!hubVersion && !sameVersion(clientVersion, hubVersion);
  const [open, setOpen] = useState(false);
  const [pwOpen, setPwOpen] = useState(false);
  const [currentPassword, setCurrentPassword] = useState("");
  const [newPassword, setNewPassword] = useState("");
  const [pwBusy, setPwBusy] = useState(false);
  const [pwError, setPwError] = useState<string | null>(null);
  const [pwDone, setPwDone] = useState(false);

  const [pkOpen, setPkOpen] = useState(false);
  const [passkeys, setPasskeys] = useState<StoredPasskeyCredential[]>([]);
  const [pkCanCreate, setPkCanCreate] = useState(false);
  const [pkBusy, setPkBusy] = useState(false);
  const [pkError, setPkError] = useState<string | null>(null);
  const [pkNewName, setPkNewName] = useState("");
  const [profileDisplay, setProfileDisplay] = useState(user.display_name);
  const [profileUsername, setProfileUsername] = useState(user.username ?? "");
  const [profileSaved, setProfileSaved] = useState(false);
  const wrapRef = useRef<HTMLDivElement>(null);
  const menuRef = useRef<HTMLDivElement>(null);
  useFitToViewport(menuRef, open, "right");

  const [linked, setLinked] = useState<AccountIdentity | null>(null);
  const loadPasskeys = useCallback(async () => {
    api
      .myIdentity()
      .then(setLinked)
      .catch(() => setLinked(null));
    try {
      const [res, caps] = await Promise.all([api.listPasskeys(), getPasskeyCapabilities()]);
      setPasskeys(res.credentials);
      setPkCanCreate(Boolean(caps.supported && (caps.platformAuthenticator || caps.conditionalGet)));
      if (res.rpId && res.userId) {
        void syncAcceptedCredentials(res.rpId, res.userId, res.credentials);
      }
    } catch (err) {
      setPkError(err instanceof Error ? err.message : "Failed to load passkeys");
    }
  }, []);

  useEffect(() => {
    if (pkOpen) {
      setProfileDisplay(user.display_name);
      setProfileUsername(user.username ?? "");
      setProfileSaved(false);
      void loadPasskeys();
    }
  }, [pkOpen, user.display_name, user.username, loadPasskeys]);

  const activeKeys = (linked?.keys ?? []).filter((k) => !k.revoked_at);
  const activeDevices = (linked?.devices ?? []).filter((d) => !d.revoked_at && d.in_roster);

  async function handleUnlink() {
    if (
      !(await askConfirm(
        "Unlink the ourchive app from this account?\n\nYour app installs and servers stop signing in here, and machines connected with them disconnect. " +
          "Your password and passkeys keep working. To use the app again, link it from the app.",
        { title: "Unlink the app", confirmLabel: "Unlink", danger: true },
      ))
    )
      return;
    try {
      await api.unlinkIdentity();
      await loadPasskeys();
    } catch (err) {
      setPkError(err instanceof Error ? err.message : "Unlinking failed");
    }
  }

  async function handleCreatePasskey() {
    setPkError(null);
    setPkBusy(true);
    try {
      const created = await registerNewPasskey(pkNewName.trim(), false);
      if (created) {
        setPkNewName("");
        await loadPasskeys();
      }
    } catch (err) {
      setPkError(err instanceof Error ? err.message : "Failed to register passkey");
    } finally {
      setPkBusy(false);
    }
  }

  async function handleRenamePasskey(cred: StoredPasskeyCredential) {
    const next = await askText("Name", cred.name, { title: "Rename passkey", confirmLabel: "Rename" });
    if (!next || !next.trim() || next.trim() === cred.name) return;
    try {
      await api.renamePasskey(cred.id, next.trim());
      await loadPasskeys();
    } catch (err) {
      setPkError(err instanceof Error ? err.message : "Rename failed");
    }
  }

  async function handleDeletePasskey(cred: StoredPasskeyCredential) {
    if (!(await askConfirm(`Remove passkey "${cred.name}"?`, { title: "Remove passkey", confirmLabel: "Remove", danger: true }))) return;
    try {
      await api.deletePasskey(cred.id);
      if (passkeys.length <= 1) forgetPasskeyUsed();
      await loadPasskeys();
    } catch (err) {
      setPkError(err instanceof Error ? err.message : "Delete failed");
    }
  }

  async function handleSaveProfile(e: FormEvent) {
    e.preventDefault();
    setPkError(null);
    setProfileSaved(false);
    setPkBusy(true);
    try {
      const res = await api.updateProfile({
        username: profileUsername.trim(),
        display_name: profileDisplay.trim(),
      });
      if (res.rpId && res.userId) {
        const acctName = res.user.username || res.user.email || res.user.display_name;
        void syncCurrentUserDetails(res.rpId, res.userId, acctName, res.user.display_name);
      }
      setProfileSaved(true);
    } catch (err) {
      setPkError(err instanceof Error ? err.message : "Profile update failed");
    } finally {
      setPkBusy(false);
    }
  }

  useEffect(() => {
    if (!open) return;
    function onDocClick(e: MouseEvent) {
      if (wrapRef.current && !wrapRef.current.contains(e.target as Node)) {
        setOpen(false);
      }
    }
    function onKey(e: KeyboardEvent) {
      if (e.key === "Escape") setOpen(false);
    }
    document.addEventListener("mousedown", onDocClick);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDocClick);
      document.removeEventListener("keydown", onKey);
    };
  }, [open]);

  async function handleChangePassword(e: FormEvent) {
    e.preventDefault();
    setPwError(null);
    setPwBusy(true);
    try {
      await api.changePassword({ current_password: currentPassword, new_password: newPassword });
      setCurrentPassword("");
      setNewPassword("");
      setPwDone(true);
      window.setTimeout(() => {
        setPwOpen(false);
        setPwDone(false);
      }, 1200);
    } catch (err) {
      setPwError(err instanceof Error ? err.message : "Failed to change password");
    } finally {
      setPwBusy(false);
    }
  }

  async function handleLogoutAll() {
    if (!(await askConfirm("Sign out of all browsers and devices?", { title: "Sign out everywhere", confirmLabel: "Sign out", danger: true }))) return;
    setOpen(false);
    await api.logoutAll();
    await onLogout();
  }

  return (
    <div className="user-flyout-wrap" ref={wrapRef}>
      <button
        type="button"
        className="btn"
        aria-haspopup="dialog"
        aria-expanded={open}
        onClick={() => setOpen((v) => !v)}
      >
        <Settings size={14} strokeWidth={1.6} />
        <span>{user.display_name}</span>
        <ChevronDown size={13} strokeWidth={1.6} />
      </button>

      {open && (
        <div className="user-flyout card" role="dialog" aria-label="User settings" ref={menuRef}>
          <div className="user-flyout-head">
            <div>
              <strong>{user.display_name}</strong>
              <div className="inline-muted mono" style={{ fontSize: 12 }}>
                {user.username ? `@${user.username}` : user.email || "Member"}
              </div>
            </div>
            <span className="tag-chip mono">{user.role}</span>
          </div>

          <div className="user-flyout-section">
            <div className="cap-row">
              <div>
                <strong>Theme</strong>
                <small>Warm Paper palette</small>
              </div>
              <div className="segmented" role="group" aria-label="Theme preference">
                <button
                  type="button"
                  className="seg-btn"
                  aria-pressed={scheme === "dark"}
                  onClick={() => onChangeScheme("dark")}
                >
                  Dark
                </button>
                <button
                  type="button"
                  className="seg-btn"
                  aria-pressed={scheme === "light"}
                  onClick={() => onChangeScheme("light")}
                >
                  Light
                </button>
              </div>
            </div>

            <label className="switch-row">
              <span>
                <strong>Animated primary buttons</strong>
                <small>Subtle iridescent gradient drift</small>
              </span>
              <input
                type="checkbox"
                checked={btnMotion}
                onChange={(e) => onChangeBtnMotion(e.target.checked)}
                {...({ switch: "" } as Record<string, string>)}
              />
            </label>

            <div className="user-flyout-meta">
              <Radio size={13} strokeWidth={1.6} />
              <span>
                {netConfig?.p2p_enabled
                  ? netConfig.allow_relay_fallback
                    ? "WebRTC P2P (with Hub fallback)"
                    : "WebRTC P2P direct only"
                  : "Hub relay streaming"}
              </span>
            </div>
          </div>

          <div className="user-flyout-foot" style={{ display: "flex", flexDirection: "column", gap: 6 }}>
            <button
              type="button"
              className="btn"
              style={{ width: "100%" }}
              onClick={() => {
                setOpen(false);
                setPkError(null);
                setPkOpen(true);
              }}
            >
              <Fingerprint size={14} strokeWidth={1.6} />
              <span>Passkeys &amp; Profile</span>
            </button>
            <button
              type="button"
              className="btn"
              style={{ width: "100%" }}
              onClick={() => {
                setOpen(false);
                setPwError(null);
                setPwDone(false);
                setPwOpen(true);
              }}
            >
              <KeyRound size={14} strokeWidth={1.6} />
              <span>Change password</span>
            </button>
            <button type="button" className="btn" style={{ width: "100%" }} onClick={() => void handleLogoutAll()}>
              <LogOut size={14} strokeWidth={1.6} />
              <span>Sign out all devices</span>
            </button>
            <button
              type="button"
              className="btn btn-danger"
              style={{ width: "100%" }}
              onClick={() => {
                setOpen(false);
                void onLogout();
              }}
            >
              <LogOut size={14} strokeWidth={1.6} />
              <span>Sign out</span>
            </button>
            <p className="versions-line">
              {isClient && <span>App {formatVersion(clientVersion)}</span>}
              {isClient && <span aria-hidden="true">·</span>}
              <span>Hub {formatVersion(hubVersion)}</span>
              {versionsDiffer && <span className="versions-warn">Versions differ</span>}
            </p>
          </div>
        </div>
      )}

      <ModalDialog open={pkOpen} title="Passkeys & Profile" onClose={() => setPkOpen(false)}>
        <div className="form-stack">
          <form className="form-stack" onSubmit={handleSaveProfile}>
            <div className="field">
              <label htmlFor="prof-display">Display name</label>
              <input
                id="prof-display"
                type="text"
                required
                value={profileDisplay}
                onChange={(e) => setProfileDisplay(e.target.value)}
              />
            </div>
            <div className="field">
              <label htmlFor="prof-user">Username</label>
              <input
                id="prof-user"
                type="text"
                value={profileUsername}
                onChange={(e) => setProfileUsername(e.target.value)}
                placeholder="e.g. ru"
              />
            </div>
            <div style={{ display: "flex", gap: 8, alignItems: "center" }}>
              <button type="submit" className="btn" disabled={pkBusy}>
                Save profile
              </button>
              {profileSaved && <span className="inline-muted">Saved &amp; synced</span>}
            </div>
          </form>

          <hr style={{ border: "none", borderTop: "1px solid var(--border-hairline)", margin: "6px 0" }} />

          <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", flexWrap: "wrap", gap: 8 }}>
            <strong>Registered Passkeys</strong>
            {pkCanCreate && (
              <div style={{ display: "flex", flexWrap: "wrap", gap: 6 }}>
                <input
                  type="text"
                  value={pkNewName}
                  onChange={(e) => setPkNewName(e.target.value)}
                  placeholder="Label (optional)"
                  style={{ width: 130, height: 32 }}
                />
                <button
                  type="button"
                  className="btn btn-primary"
                  disabled={pkBusy}
                  onClick={() => void handleCreatePasskey()}
                >
                  <Plus size={14} strokeWidth={1.6} />
                  <span>Create passkey</span>
                </button>
              </div>
            )}
          </div>

          <p className="field-hint" style={{ margin: 0 }}>
            Optional. A passkey signs you in to this website only. It isn&apos;t your ourchive identity, which stays in
            the app and needs no passkey.
          </p>

          {isClient && (
            <div className="user-flyout-meta" style={{ justifyContent: "space-between" }}>
              <span>Passkeys belong to the hub&apos;s website. Add or remove them there.</span>
              <button
                type="button"
                className="btn btn-sm"
                onClick={() => {
                  // Signed in already when the identity is linked; otherwise the plain address.
                  const hub = activeClientHub();
                  if (hub?.identity_linked) {
                    clientBridge.openInBrowser(hub.id).catch(() => openExternal(hubOrigin()));
                  } else {
                    openExternal(hubOrigin());
                  }
                }}
              >
                Open in browser
              </button>
            </div>
          )}

          {passkeys.length === 0 ? (
            <p className="inline-muted" style={{ margin: 0 }}>
              No passkeys registered yet.
            </p>
          ) : (
            <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
              {passkeys.map((cred) => (
                <div
                  key={cred.id}
                  style={{
                    display: "flex",
                    alignItems: "center",
                    justifyContent: "space-between",
                    gap: 8,
                    padding: "8px 10px",
                    border: "1px solid var(--border-hairline)",
                    borderRadius: 8,
                  }}
                >
                  <div style={{ minWidth: 0 }}>
                    <div style={{ fontWeight: 500, display: "flex", alignItems: "center", gap: 6 }}>
                      <Fingerprint size={14} strokeWidth={1.6} />
                      <span>{cred.name}</span>
                      {cred.credentialBackedUp && <span className="tag-chip">Synced</span>}
                    </div>
                    <div className="inline-muted" style={{ fontSize: 12 }}>
                      Added {new Date(cred.registeredAt).toLocaleDateString()}
                      {cred.lastUsedAt ? ` · Last used ${new Date(cred.lastUsedAt).toLocaleDateString()}` : ""}
                    </div>
                  </div>
                  <div style={{ display: "flex", gap: 4 }}>
                    <button
                      type="button"
                      className="btn btn-ghost"
                      title="Rename passkey"
                      onClick={() => void handleRenamePasskey(cred)}
                    >
                      <Pencil size={13} strokeWidth={1.6} />
                    </button>
                    <button
                      type="button"
                      className="btn btn-ghost"
                      title="Delete passkey"
                      onClick={() => void handleDeletePasskey(cred)}
                    >
                      <Trash2 size={13} strokeWidth={1.6} />
                    </button>
                  </div>
                </div>
              ))}
            </div>
          )}

          {activeKeys.length > 0 && (
            <>
              <hr style={{ border: "none", borderTop: "1px solid var(--border-hairline)", margin: "6px 0" }} />
              <strong>Linked app identity</strong>
              <p className="inline-muted" style={{ margin: 0 }}>
                The ourchive app signs in to this account with a key
                {activeKeys.length === 1 ? ` (${activeKeys[0].fingerprint})` : "s"}, from{" "}
                {activeDevices.length === 0
                  ? "no devices yet"
                  : activeDevices.map((d) => `${d.name}${d.kind === "server" ? " (server)" : ""}`).join(", ")}
                . If you didn&apos;t link it, unlink it and change your password.
              </p>
              <div>
                <button type="button" className="btn btn-sm" onClick={() => void handleUnlink()}>
                  Unlink the app
                </button>
              </div>
            </>
          )}

          {pkError && (
            <div className="alert-error" role="alert">
              {pkError}
            </div>
          )}
        </div>
      </ModalDialog>

      <ModalDialog open={pwOpen} title="Change password" onClose={() => setPwOpen(false)}>
        <form className="form-stack" onSubmit={handleChangePassword}>
          <p className="page-sub" style={{ marginTop: 0 }}>
            Changing your password automatically signs out all other active sessions.
          </p>
          <div className="field">
            <label htmlFor="pw-current">Current password</label>
            <input
              id="pw-current"
              type="password"
              autoComplete="current-password"
              required
              value={currentPassword}
              onChange={(e) => setCurrentPassword(e.target.value)}
            />
          </div>
          <div className="field">
            <label htmlFor="pw-new">New password</label>
            <span className="field-hint">At least 8 characters.</span>
            <input
              id="pw-new"
              type="password"
              autoComplete="new-password"
              required
              minLength={8}
              value={newPassword}
              onChange={(e) => setNewPassword(e.target.value)}
            />
          </div>
          {pwError && (
            <div className="alert-error" role="alert">
              {pwError}
            </div>
          )}
          {pwDone && (
            <div className="status-banner" role="status">
              <Check size={14} strokeWidth={1.8} />
              <span>Password updated. Other sessions signed out.</span>
            </div>
          )}
          <div className="modal-actions">
            <button type="button" className="btn" onClick={() => setPwOpen(false)}>
              Cancel
            </button>
            <button type="submit" className="btn btn-primary" disabled={pwBusy}>
              {pwBusy ? "Updating…" : "Update password"}
            </button>
          </div>
        </form>
      </ModalDialog>
    </div>
  );
}
