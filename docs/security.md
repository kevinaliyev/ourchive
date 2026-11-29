# Security Model

Ourchive is built for private and semi-private groups pooling personal hardware. Its security model is centered on **owner sovereignty**: contributing storage to a Hub must never give another user—not even the Hub's Host Admin—control over your filesystem.

---

## Non-Negotiable Invariants

1. **Owner Sovereignty Over Local Nodes**
   - Only a node's owner can mount/unmount folders, trigger native OS folder pickers or "Reveal in File Manager", change node read-only/bandwidth settings, or grant write/delete permissions on their mounts.
   - **Host Admins** can manage Hub policy, users, groups, invites, broadcasts, and share moderation, but **cannot** write, delete, mount, or grant write/delete ACLs on another user's machine.
2. **Defense-in-Depth at the Agent**
   - Every mount is opened with Go's `os.OpenRoot`, enforcing kernel/OS-level path confinement against `../` and symlink traversal.
   - Running an Agent with `--read-only` rejects all mutating HTTP and P2P DataChannel operations locally, independent of Hub state.
   - `--allow-dir` restricts mountable paths to an explicit local whitelist.
   - **Folders are approved on the machine.** A hub can only ask a machine to share a path. The machine serves a share only if its folder was approved there, per hub: picked in the machine's own folder or file picker, approved in the desktop app on that computer, or with `ourchive-agent approve`. An `--allow-dir` counts as approval for what's inside it. Anything else stays listed as "Not approved on that machine", isn't read, and gets no health marker. A compromised hub, or anyone with its database, therefore can't make a contributor share a folder they didn't choose.
3. **Subdomain Isolation for Public Shares**
   - Public share links and raw media embeds are served exclusively on a separate subdomain (`s.yourdomain.com`).
   - Session cookies are scoped strictly to the main app domain (`archive.yourdomain.com`), ensuring zero cookie overlap and preventing cross-origin session access from user-uploaded HTML/SVG/media files.

---

## Authentication

Ourchive supports three authentication methods that can be combined per account:

### 1. Invite-Only Accounts + Argon2id
- Open public signup is disabled. New accounts require a valid single-use or multi-use **Invite Key** issued by an authorized member.
- Every account records its inviter in a **lineage tree**, visible to Admins for community accountability.
- Passwords are hashed with **Argon2id** and protected by per-IP rate limiting on auth, invite, and enrollment endpoints. At most four password hashes run at once, so a flood of attempts queues instead of exhausting memory, and an unknown email costs the same work as a wrong password.
- Client addresses come from `X-Forwarded-For` / `X-Real-IP` only when the request arrives from a trusted proxy (`OURCHIVE_TRUSTED_PROXIES`; loopback and private addresses by default), read from the right so a client can't pick its own address.
- Share passwords allow 10 tries per share and address, then one every 6 seconds.

### 2. Passkeys (WebAuthn / FIDO2)
- Implemented via `github.com/go-webauthn/webauthn` on the Hub and browser-native WebAuthn APIs (with `webauthn-polyfills`) in the Web UI.
- Supports discoverable sign-in with **Conditional UI** (`autocomplete="username webauthn"`), explicit Passkey login, multi-device Passkey registration, and credential renaming/removal.
- Implements the **WebAuthn Signal API** (`signalUnknownCredential`, `signalAllAcceptedCredentials`, `signalCurrentUserDetails`) so password managers stay synchronized when a credential is revoked or a username changes.

### 3. OpenID Connect (OIDC)
- Standard **OIDC Discovery + Authorization Code Flow with PKCE (`S256`)**.
- Supports multiple Admin-configured providers simultaneously (Google, Authentik, Keycloak, Pocket ID, or custom issuers).
- Automatically links existing accounts by verified email; new OIDC users are still gated by a valid Invite Key.

---

## Per-Mount Group ACLs

Access to contributor mounts is controlled through `mount_group_acls`:

- **Default Behavior**: A mount with zero ACL rows remains readable and shareable by authenticated Hub members, while write and delete stay restricted to the node owner.
- **Scoped Access**: Once a node owner attaches one or more group ACL rows to a mount, only the owner and members of permitted groups can access it according to the granted flags (`can_read`, `can_write`, `can_delete`, `can_share`).
- **Enforced Everywhere**: ACL checks are enforced across directory listings, file downloads, uploads, renames, deletes, `.zip` exports, global search, and WebRTC P2P DataChannel grants (`can_write` is signed/verified by the Hub during SDP negotiation).

---

## Tiered Audit Logging

Every sensitive action (auth events, invite creation/redemption, node enrollment, share creation/revocation, ACL changes, admin policy updates) is recorded in `audit_logs`:

- **Host Admin**: Full audit log visibility and filtering across the Hub.
- **Group Admin**: Scoped visibility limited to their own managed groups.
- **Regular Members**: No access to other users' audit trails.

---

## Local paths stay with the owner

`/api/nodes` gives a machine's owner each share's local path. Everyone else, Host Admins
included, gets the share's name, its access level and its health, with the path and any detail
that names it removed. A folder that's missing or unavailable on its machine answers members with
a plain message instead of the machine's own error.

## Disabling a member

Host Admins can **disable** a member instead of deleting them. A disabled member's sessions end
and every sign-in method refuses them (password, passkey, OIDC, the app's browser handoff, key
sign-in); their machines are disconnected and refused; their public share links answer "not
found"; and invites they created stop working. Nothing is removed, and **Enable** restores it all.
Deleting a member still removes their account and everything tied to it on the hub.

## Sign-in hardening

- **Sessions are stored hashed.** The database holds a SHA-256 of each session token, so a copy of
  it can't be used to sign in. Sessions from before this change are re-stored hashed on first use.
- **First-run setup needs a code.** A hub with no accounts prints a setup code in its log
  (`OURCHIVE_SETUP_CODE` sets it), and creating the first Host Admin requires it.
- **Linking the app needs a recent sign-in.** Attaching an app identity gives lasting key access,
  so it's refused on sessions older than 10 minutes. Members see a linked identity (its key and
  devices) in their account settings on the website and can unlink it; that revokes the keys,
  ends app sessions and disconnects machines linked to them, and keeps password and passkey
  sign-in.
- **Machine handshakes are one-time and hub-bound.** Agents that see `agent_handshake: 2` in
  `/api/health` open the tunnel with the signature in headers (not the URL, so it stays out of
  proxy logs), over the hub ID, the node ID, a random nonce and the time. The hub accepts each
  signature once within its 90-second window. Older agents still use the query-string handshake.

## Cross-site requests

A browser may change things through `/api` only from the hub's own pages. Writes a browser marks
`Sec-Fetch-Site: cross-site` or `same-site` are refused, so a sibling subdomain (including the
share host) can't use a member's session cookie. Thumbnails are served only as raster image types,
under the same sandbox policy as files.

## Devices

Removing a device from its owner's device list, revoking it, revoking its account key, moving to a
new identity or deleting the member closes the live tunnel of every machine linked to that device
at once. Connected machines are also re-checked about once a minute.

## Transport

Hubs are reached over https, and the agent tunnel over `wss://`. The desktop app and
`ourchive-agent enroll` refuse plain `http://` except for a hub on the same computer (`localhost`,
loopback IPs); `OURCHIVE_ALLOW_INSECURE_HUBS=1` lifts that for testing. The hub itself speaks plain
HTTP behind a TLS proxy (Caddy in the deployment guide), binds to `127.0.0.1` in the systemd unit,
and sends `Strict-Transport-Security` on requests that arrived over https.

## Local service socket

The app's background service (and `ourchive-agent run`) serve a per-user socket. On Linux and
macOS it is `0600` and connections from another user ID are refused; on Windows it sits in
`%LOCALAPPDATA%`, which only the user (and administrators) can reach. The identity, its password
and keys stay in the window and never cross it. `add-hub` only accepts configs in the agent's
own hubs folder.

The app's service also keeps the hub sessions and proxies the window's hub calls with them.
- **What crosses the socket.** The window sends a session to the service once, after a sign-in
  it made. It reads one back only for linking a hub, pairing a server and native downloads.
- **The proxy's limits.** It forwards only `/api/` and `/downloads/` paths, and only to hub
  addresses that pass the https-except-localhost rule.
- **Who can use it.** Any process of the same user that can open the socket can make hub calls
  with those sessions. That's no more than it could do before, by reading the session file.
- **Internal headers.** The service removes any internal `X-Ourchive-Session` or
  `X-Ourchive-Unreachable` header a hub sends, so a hub can't fake a sign-in or an outage.

## Desktop App

The [desktop app](client.md) puts a local proxy and an `ourchive://` handler between the UI and the
hub. Each has its own safeguards:

- **Sessions stay out of the webview.** The proxy keeps each hub's session in a `0600` file
  (`sessions.json`, held by the background service when it runs), adds it to outbound requests and
  drops `Set-Cookie` from responses.
- **No cross-origin use of the proxy.** The proxy strips the browser's `Origin`/`Sec-Fetch-*`
  headers, so the hub's own cross-site check can't see them. The app enforces it instead: requests
  marked `Sec-Fetch-Site: cross-site` or `same-site` are refused, and every proxied response gets
  `default-src 'none'; sandbox`, replacing any policy the hub sent. An HTML file previewed from a hub therefore can't call the
  hub as the user.
- **Bridge mutations need a custom header** (`X-Ourchive-Client`), which another origin can't send
  without a CORS preflight that the bridge never grants. Only `http(s)` links can be opened
  externally, and downloads only come from the active hub's `/api` or `/downloads` paths.
- **Browser sign-in uses PKCE.** One-time codes are bound to an S256 challenge, expire after
  2 minutes, and are burned on the first exchange attempt. The app only accepts an `ourchive://auth`
  link whose state it issued itself. On the website, the user has to confirm before the code is
  released.
- **`ourchive://enroll` never acts by itself.** A hub that a computer contributes to can request any
  local folder be mounted (subject to `--allow-dir`), so the app shows the hub's address and asks
  for confirmation. Enrollment started inside the app always targets the active hub.
