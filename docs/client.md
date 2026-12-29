# Desktop Client

The **Ourchive app** (`client/`) is a native desktop application for members and contributors. It
shows the same React UI the hub serves, in a native window, and on desktop platforms it also runs
the contributor agent in the same process. It replaces the old routine of keeping an
`ourchive-agent run` console window open.

| | Hub website | Desktop app | Headless agent (`ourchive-agent`) |
| :--- | :--- | :--- | :--- |
| Browse, preview, upload, share | ✅ | ✅ | — |
| Several hubs side by side | one per site | ✅ hub switcher | ✅ |
| Contribute this computer | via the agent | ✅ built in | ✅ |
| Runs with no window | — | ✅ tray | ✅ service |
| Platforms | any browser | Windows, macOS, Linux (mobile: members only) | Windows, macOS, Linux, NAS |

Use the headless agent for servers and NAS boxes without a desktop. Use the app on computers people
sit at.

---

## How it behaves

- **Sharing runs in a background service.** The window starts `ourchive --service` (the same
  executable, no window) and drives it over the local service socket. If the window crashes or is
  killed, the service keeps sharing, and the next window reconnects to it. If the service can't
  start, the window runs sharing itself, as before.
- **Hub sessions live in the service too.** The service keeps them in `sessions.json` and makes
  the window's hub calls with them, so the window holds no session of its own. Without the service
  (it couldn't start, `ourchive-agent run` is sharing instead, or on phones), the window keeps the
  same file itself.
- **The window closes to the tray.** The window and the service keep running. **Quit Ourchive** in
  the tray stops both.
- **The tray shows contributor status.** The icon is grey when nothing is enrolled, green when every
  hub is connected, amber while reconnecting and red when a hub has given up. Hover it for details
  per hub.
- **Connection failures don't need a terminal.** Each hub retries 5 times with backoff, then waits.
  The app sends one notification, and **Retry connections** in the tray, or **Retry** in the window,
  starts it again. The app sends another notification when it recovers.
- **Start at login** in the tray registers the app to start hidden in the tray (`--background`).
- **Logs** are written to `client.log` (the window) and `service.log` (the background service) next to the agent's log (see [agent.md](agent.md#agent-logs--retry-behavior)).
  Use **Show log file** in the tray to open the folder.

### Only one agent per computer

The CLI agent and the app's service share a per-user lock (`~/.config/ourchive/agent.lock`). If
`ourchive-agent run` already holds it, the window connects to that process's socket instead and
manages contributing through it. To move contributing into the app's own service:

```bash
ourchive-agent service uninstall   # remove the login item
# stop the running agent (Task Manager / Activity Monitor / systemctl --user stop ourchive-agent)
```

Both use the same per-hub configs in `~/.config/ourchive/hubs/`, so nothing needs re-enrolling.

---

## Architecture

```text
┌──────────────────────────────── Ourchive app window ───────────────────────────────┐
│                                                                                     │
│  Native window (WebView2 / WKWebView / WebKitGTK)                                    │
│   └─ bundled React UI (web/, built with --mode client)                               │
│        │ fetch("/api/…")         │ fetch("/_client/…")                               │
│        ▼                         ▼                                                   │
│  internal/clientcore     bridge: hubs, browser sign-in, downloads, identity, agent   │
│        │ /api, /downloads (local socket, HTTP)                                       │
│  client/ (Wails v3): tray, window, notifications, dialogs, ourchive:// links         │
└────────┼────────────────────────────────────────────────────────────────────────────┘
         ▼
┌──────────────────────── ourchive --service (no window) ────────────────────────────┐
│  internal/hubsession  ── reverse proxy ──► active hub (session attached)           │
│  internal/agentcore Runner ── WSS + yamux ──► each enrolled hub                     │
│  internal/hostservice + internal/ipc: the local socket the window and CLI use       │
└─────────────────────────────────────────────────────────────────────────────────────┘
```

Without the service, `internal/hubsession` and the `Runner` run inside the app process instead.

- **`internal/agentcore`** is the agent's engine: enrollment, the tunnel, and a `Runner` that keeps
  every hub connected, parks hubs that run out of retries, and publishes per-hub status
  (`internal/agentstatus`). It never touches stdin, stdout or `os.Exit`. Both `cmd/agent` and the
  app use it.
- **`internal/clientcore`** is the app's backend and doesn't depend on any GUI toolkit. It is an
  `http.Handler` placed in front of the bundled UI:
  - `/api/*` and `/downloads/*` are proxied to the **active hub**. The window checks the origin
    and adjusts the request for the webview, then hands it to `internal/hubsession`: over the local
    socket to the background service, or in-process without one. That attaches the hub session
    kept in `~/.config/ourchive/client/sessions.json` (mode `0600`). `Set-Cookie` responses update
    that file instead of reaching the webview. Saved hubs and the active hub stay in `state.json`
    next to it.
  - `/_client/*` is a small JSON bridge: saved hubs, switching, browser sign-in, native save
    dialogs, agent retry and enrollment. The UI follows changes by long-polling
    `GET /_client/state?since=<version>`.
- **`client/`** is a separate Go module, so the hub and the headless agent still build with
  `CGO_ENABLED=0` and no GUI toolkit. It wires `clientcore` to Wails v3 and holds no other logic.
  The tray's labels and icons live in `client/internal/trayui` so they can be tested without a GUI.

### One UI, two builds

`web/src/platform.ts` is the only place the website and the app differ:

| | `npm run build` (hub website) | `npm run build:client` (app) |
| :--- | :--- | :--- |
| `isClient` | `false` | `true` |
| `hubOrigin()` | `window.location.origin` | the active hub's address |
| Downloads / external links | browser default | native save dialog / system browser |
| Hub switching | — (each hub is its own site) | top-bar switcher |
| Passkeys and SSO | in the page | "Sign in with your browser" (see below) |

Components call `isClient`, `hubOrigin()` and `openExternal()` instead of reading
`window.location` or the build mode. Client-only components live in
`web/src/components/ClientChrome.tsx`.

### Windows webview limitation

On Windows, Wails (WebView2) delivers a response to the page only after the Go handler has
finished, so responses can't stream there. Because of that:

- The app follows its own state by long-polling instead of server-sent events.
- The hub's live `/api/events` stream is refused with `501` on Windows, and the UI falls back to its
  15-second refresh. macOS and Linux stream normally.
- Video and audio previews are fetched in 8 MiB ranges (the proxy caps open-ended `Range`
  requests), so a long video isn't pulled into memory at once. Images and PDFs load whole.
  Downloads are unaffected: they go straight to disk from Go via the native save dialog.

Because the app bundles its own copy of the UI, it can be older or newer than a hub it talks to.
`/api/health` reports `api_version`. The app compares it with `clientcore.APIVersion` and shows a
banner when they differ. Bump `clientAPIVersion` in `cmd/hub/routes_client.go` only for breaking API
changes.

---

## Signing in

**Password** sign-in works inside the app. The request goes through the proxy, and the app keeps
the resulting session.

**Passkeys and SSO** are tied to the hub's web address, so they can't run inside the app's window.
**Sign in with your browser** uses a handoff instead. It's the app's main sign-in button, above the
password form, because a browser that's already signed in to the hub only has to approve the app.
"Sign in with your identity" comes first on hubs the identity is linked to. The handoff works like this:

1. The app creates a random PKCE verifier and opens
   `https://<hub>/?client_auth=<S256 challenge>&client_state=<state>` in the system browser.
2. The user signs in on the website with any method. The website keeps the request across SSO
   redirects and then asks **Continue to the app?**
3. The website calls `POST /api/auth/client/authorize`. The hub issues a one-time code (valid for
   2 minutes, bound to the challenge) and returns `ourchive://auth?code=…&state=…`, which the
   browser hands to the app.
4. The app checks that the state is one it issued, then calls `POST /api/auth/client/exchange`
   with the code and the verifier, and gets a new session of its own.

The code is burned on the first exchange attempt, and it is useless without the verifier, which
never leaves the app. Another program that registers `ourchive://` and intercepts the link gets
nothing.

### Signing in to the website with the app

It also works the other way round: the app signs a browser in to a hub's website with your
identity, so the website needs no password or passkey. Your identity is your key, kept in the app.
The recovery phrase is only for restoring the identity. Passkeys are an optional website sign-in
and have nothing to do with it. This works on any hub the identity is linked to.

- **From the app.** In the hub menu, the icon beside a linked hub is **Open <hub> in your browser**.
  The account menu's "Open in browser" does the same.
- **From the website.** On the sign-in page, press **Sign in with the Ourchive app**. The page opens
  `ourchive://signin?hub=<its address>`, and the app asks **Sign in to the website?** One click
  does the rest. If the app doesn't have that hub, or the identity isn't linked there, the prompt
  says so and does nothing.

Either way, the steps are:

1. Over the session its key opened, the app asks the hub for a one-time code
   (`POST /api/auth/web-handoff`). The code lasts 60 seconds, works once and is stored hashed. If
   the session has expired or wasn't opened with the key, the app signs in with the key first,
   which needs the identity unlocked.
2. The app opens `<the saved hub address>/auth/app?code=…` in the default browser.
3. The hub sets the browser's session cookie and redirects to `/`, so the code leaves the address
   bar. The page remembers that this browser has used the app. From then on its sign-in page
   offers the app first, then email and password, then **Other ways to sign in**.

On the website side:
- If the default browser isn't the one where you pressed the button, the default browser gets
  signed in instead, and the page says so.
- When it is the same browser, the original tab notices the new session and goes on by itself.
- If the app doesn't take focus within a few seconds, the page offers **Don't have the app? Get
  it**, with the hub's download.

The code is refused unless the browser opened it itself, so a link from someone else can't sign
you in to their account. Revoking the device later signs those browsers out. `docs/security.md`
has the reasoning.

---

## Contributing from the app

- **Contribution → This computer → Contribute this computer** enrolls the machine with the
  **active** hub. The page can't name another hub.
- **One-click from the website:** the hub's *Connect a machine* dialog has **Open in Ourchive app**,
  an `ourchive://enroll?hub=…&token=…` link. The app never acts on that link by itself. It shows the
  hub's address and asks for confirmation first, because a hub this computer contributes to can ask
  for local folders to be shared. Only accept links you started yourself.

---

## Mobile

Phones suspend background apps, so they can't keep a contributor tunnel open. Mobile builds compile
the client without the agent (`contributor_mobile.go`). The UI then hides contributing and says why.
The rest (browse, preview, upload, download, share, several hubs) is the same code. Wails v3's
mobile support is still experimental, so treat mobile builds as previews.

---

## Getting the app from the hub website

The hub's **Contribution** page has an **Ourchive desktop app** card, and the *Connect a contributor
machine* dialog has the same control. **Open Ourchive app** hands an `ourchive://` link to the
browser, which opens the app if the OS has it registered. If the page is still in front a moment
later, the app probably isn't installed, so **Download for \<your OS\>** is highlighted.

The link is `ourchive://open?hub=<the page's address>`. If the app already has that hub, it switches to
it. If not, it opens **Add hub** with the address filled in. It adds nothing until the user clicks
**Add hub**, which checks the hub as usual. The suggestion expires after 10 minutes. The link never
signs in or enrolls anything. An address the app can't parse is ignored, and the window still comes
to the front.

On Windows the app registers `ourchive://` for the current user (HKCU, no admin rights) each time it
starts from a new location, so a built or unzipped copy works without the installer. The installer
registers the same scheme; whichever copy started last handles the links. macOS and Linux get the
scheme from the app bundle and the `.desktop` file instead.

Two limits come from the browser, not from Ourchive: a web page can't tell whether an app is
installed (it only guesses from whether the page lost focus), and it can't run a downloaded file, so
the user runs the installer themselves. Unsigned builds also trigger SmartScreen on Windows and
Gatekeeper on macOS until the installers are code-signed.

The sign-in page offers the app too, under **Sign in with the Ourchive app**, when the app doesn't
take focus. So `GET /api/client/download`, which lists the installers, needs no session.

The hub offers installers from the first of these that has any:

1. **A GitHub release.** Set `OURCHIVE_CLIENT_RELEASE_REPO=owner/repo`. The hub offers the newest
   *published* (not draft, not pre-release) release whose tag starts with `client-v`, caches the
   lookup for 10 minutes and keeps serving the last answer if GitHub is unreachable. Only files under
   that repository's releases are ever offered.
2. **Files on the hub.** Put installers in `OURCHIVE_DIST_DIR` (default `dist/`) with the names
   below. The hub serves them from `/downloads/`, like the agent binaries.

| System | File name |
| --- | --- |
| Windows | `ourchive-client-windows-amd64.exe` |
| macOS (Apple silicon) | `ourchive-client-macos-arm64.zip` |
| Linux | `ourchive-client-linux-amd64.AppImage` |

With neither, the card says the hub doesn't host the app yet.

### Publishing a release

Push a tag such as `client-v0.1.0`. The **Build Ourchive App** workflow builds all three installers
with the names above and attaches them to a **draft** release. Review it, then publish it. Untick
**Set as the latest release** when you do: the agent's install commands use `releases/latest`, and a
client-only release has no agent files.

### Trying it without a release

Build the app (see below), copy the installer from `client/bin/` into the hub's `dist/` folder under
the name from the table, and open the Contribution page on a hub started from that folder. The card
then offers that file as the download.

## Building

Prerequisites: Go 1.26, Node 22, and the [Wails v3 platform dependencies](https://v3.wails.io/getting-started/installation)
(WebView2 on Windows, Xcode command line tools on macOS, `libgtk-4-dev` and `libwebkitgtk-6.0-dev` on
Linux).

```bash
go install github.com/wailsapp/wails/v3/cmd/wails3@v3.0.0

cd client
./scripts/bootstrap-build-assets.sh   # once: generates build/ (installers, Info.plist, icons, ourchive://)
# Windows PowerShell: .\scripts\bootstrap-build-assets.ps1 (plain `bash` there is often WSL, which cannot see wails3)
go mod tidy                           # once: writes client/go.sum

wails3 task build                     # builds ../web in client mode, then the app → bin/ourchive
# Windows: .\scripts\add-start-menu-shortcut.ps1 once puts "ourchive" (bin\ourchive.exe) in Start and search
wails3 task package                   # installer / .app / AppImage for the current OS
wails3 task dev                       # live reload against the Vite dev server
```

To package `ourchive.exe` on Windows with `winstaller` instead of NSIS, run
`.\client\scripts\build-winstaller.ps1` (uses `client/build/windows/winstaller/` and writes
`dist/ourchive-client-windows-amd64.exe`).

Product metadata and the `ourchive://` scheme are set in `client/build/config.ourchive.yml`. After
changing that file, rerun `wails3 task common:update:build-assets`.

Production Windows builds use `-H windowsgui`, so the app never opens a console window.

### Tests

```bash
go test ./internal/agentcore ./internal/agentstatus ./internal/clientcore ./internal/handoff ./cmd/hub
(cd client && go test ./internal/...)
(cd web && npx tsc --noEmit)
```
