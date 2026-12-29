# Testing

This page lists what the automated tests cover, what still needs a person, and how to check it.
Commands are for PowerShell from the repository root unless noted.

## Running the automated tests

```powershell
go test ./...                              # hub, agent and every internal package
cd client; go test . ./internal/...; cd .. # the desktop app's Go module
npm --prefix web run build                 # typecheck and build the website
npm --prefix web run build:client          # typecheck and build the app's UI
```

`go test ./...` inside `client/` also tries to build `client/build/ios`, which has no `main`.
Use `go test . ./internal/...` there instead.

## What the automated tests cover

| Area | Tests | Covers |
| :--- | :--- | :--- |
| Identity crypto | `internal/identity` | BIP39 vectors, every key derivation against fixed vectors, the identity file format (a fixed file vector), certificates, device lists, signed actions, move statements |
| Hub identity protocols | `cmd/hub/identity_routes_test.go` | Hub key pinning, join (with avatar), key sign-in (replay, stale and revoked cases), device lists, link, move, relink, revoking keys and devices, admin labels |
| App identity, end to end | `cmd/hub/client_identity_e2e_test.go` | The app's backend against a real hub over HTTP, with sessions and device keys in a stand-in service: create, join by invite link, lock/unlock with automatic sign-in, key sign-in while locked, a sign-out that sticks, backup and restore on a second device, linking a web account, keep-unlocked across a restart, refusing a hub whose key changed |
| Server pairing | `cmd/hub/pairing_routes_test.go`, `cmd/hub/client_pairing_e2e_test.go`, `cmd/hub/server_pair_e2e_test.go`, `cmd/hub/host_link_e2e_test.go` | Start, look up, approve, collect; another member or another key refused; device certificates refused; a server key can't open a session; the app's own device stays on the list. End to end: the real `ourchive-agent pair` code against the app's approval, the fingerprint matching on both sides, the tunnel accepting the server, pairing again keeping the same machine, and `401 device revoked` after revoking it. Token-enrolled machines moving onto key sign-in from the app and with `pair`, linking twice doing nothing, a removed host not being re-certified, and a reconnect clearing the link |
| Reconnecting a machine | `internal/tunnel/reconnect_test.go`, `internal/agentcore/reconnect_test.go` | A reconnect token keeps the node, folders and settings; only the owner may reconnect; the old key is refused; a deleted machine is refused; the agent stops retrying on both and says why |
| Tunnel errors | `internal/agentcore` | A hub that never answers gives "can't reach … no answer within …" without the signed URL; ordinary HTTP errors keep retrying |
| Transport rules | `internal/hubaddr`, `internal/clientcore`, `internal/agentcore`, `cmd/hub/headers_test.go` | `http://` only for this computer, the `OURCHIVE_ALLOW_INSECURE_HUBS` override, enroll refusing plain http, HSTS only over https |
| Device lists from the hub | `cmd/hub/roster_restore_e2e_test.go` | A phrase-restored device finds its account on a re-added hub, signs in, and joins the existing device list (the first device and a server stay); both devices list the same three; another identity isn't recognized; the fetch refuses another key, an old timestamp and an unknown account |
| Folder approval | `internal/agentcore/approved_test.go`, `internal/clientcore` | A hub can't share an unapproved folder; folders a config already shared are approved once on upgrade; subfolders of approved folders pass, look-alike siblings don't; approvals are per hub; `--allow-dir` counts as approval and still limits; unapproved folders get no health marker; `ourchive-agent approve` stops listing a folder once it's approved; the app's approve route needs the bridge header and an enrolled hub |
| Removing a device from all hubs | `cmd/hub/remove_everywhere_e2e_test.go` | A server on two hubs (a different key on each) is found by name on both and removed from both; this app install never matches |
| Phase 6/7 follow-ups | `cmd/hub/hardening_test.go`, `internal/agentcore/capplan_test.go` | Local paths only for the owner; the device-wide upload cap split across live hubs, a capped hub's spare share going to the others, and no device cap leaving each hub's own |
| Website sign-in with the app | `cmd/hub/web_handoff_test.go`, `cmd/hub/web_signin_e2e_test.go`, `internal/clientcore` | The hub: a code only over a key session (not a password session, not a browser signed in with a code); the browser lands at `/?signed_in=app` with its own session and an earlier one ended; `no-store` and `no-referrer`; replay; a code inside its 60 s window works and one after it doesn't; at most five waiting; a link or redirect from a page (cross-site, same-site, same-origin) refused and the code burned; a disabled member, a revoked device, a device dropped from the list and an unlinked account refused, with revoking signing those browsers out. End to end, with the app's backend against a real hub: Open in your browser from the hub menu, a forwarded link refused, signing in with the key first when the app has no session, asking to unlock when locked, the website's `ourchive://signin` waiting for a click, declining, an unknown hub and an unlinked hub explained without opening anything, a non-hub address refused; without an identity the link is refused |
| Disabling a member | `cmd/hub/disable_member_test.go` | You can't disable yourself; a disabled member's session stops, sign-in is refused, they can't act as admin, their invites stop; enabling restores sign-in |
| Sign-in hardening | `internal/auth/sessions_test.go`, `cmd/hub/hardening_test.go`, `cmd/hub/link_hardening_e2e_test.go`, `internal/tunnel/handshake2_test.go`, `internal/agentcore/handshake_test.go` | Session tokens stored hashed and old ones re-stored; setup refused without the code; an hour-old session can't link the app, a fresh one can; members see and unlink their identity, which stops key sign-in and keeps the password session; handshake 2 accepted, refused when replayed or signed for another hub, distinct per attempt, and used only when the hub offers it |
| Hardening | `internal/audit`, `cmd/hub/hardening_test.go`, `internal/tunnel/device_revoke_test.go` | Client addresses only from a trusted proxy, read from the right; same-site and cross-site API writes refused; thumbnails only as image types; a revoked device's live tunnel closed at once and its reconnect refused, a failing check only temporary (503) |
| App backend | `internal/clientcore` | Hub proxy (a hub's own security policy is replaced by the sandbox), sessions, the bridge's header check, deep links, `ourchive://open?hub=` switching to or suggesting a hub. The proxy, sign-in, download and Range tests run twice: sessions in the window, and in a stand-in service over a real socket. Sessions saved in `state.json` by older versions move out on start. The folder and file picker for this computer opens in the window and approves what it picks, only for a hub this computer contributes to; a cancelled pick approves nothing. While the app's own service doesn't answer, contributing shows why and the retry and stop route works only then |
| Hub sessions | `internal/hubsession`, `internal/ipc` | Sessions kept per hub address in a `0600` file, insecure addresses refused, expired ones dropped, import only filling gaps, a damaged file starting signed out, the file re-read after another process changed it. Through the service: sign-in and sign-out captured there and reported to the window, the webview's cookie and origin never forwarded, a hub's fake internal headers ignored, a 3 MiB upload intact, unreachable hubs reported, only `/api/` and `/downloads/` to valid hub addresses proxied. A request the webview cancels (outside an `http.Server`, as in the window) logs nothing; other proxy errors still do. The socket's protocol switch and its message size limit |
| Local service socket | `internal/ipc`, `internal/hostservice` | Calls, errors, pushed events, refusing a second service, replacing a stale socket, status/retry/subscribe over the socket; `add-hub` refusing configs outside the hubs folder; `shutdown` |
| Background service (phase 4) | `client/remote_agent_test.go`, `client/service_stuck_test.go`, `client/afterready_test.go`, `client/spawn_real_test.go`, `cmd/hub/client_identity_e2e_test.go` | The window follows the service's status live, forwards add-hub and retry, and reconnects (starting it again) after it goes away. Quitting stops the app's own service (never `ourchive-agent run`) and starts nothing. It uses the app's own service's sessions (and reloads them after a restart), and keeps its own with `ourchive-agent run`. The app-against-a-real-hub tests (join, unlock, key sign-in, link, pairing, restore) run with sessions in a stand-in service. With `OURCHIVE_TEST_APP_EXE` set to a built app: the window's spawn path starts a real detached `--service` in a throwaway profile, checks its sessions and proxy answer, and stops it. When the app's own service holds the agent lock but doesn't answer, the window says so (not "the ourchive-agent service"); Try again uses the service once it answers; Stop it ends that process (only if it runs the same program), takes the lock and shares from the window. The window's asset middleware waits until the core exists, which is built only after Wails has handed a second launch to the running copy |
| Host health | `internal/hosthealth`, `internal/agentcore/health_test.go`, `internal/tunnel/health_test.go` | Every status (ok, unavailable, missing, replaced, changed), markers, the grace rule, the event log, reading a real volume ID. The agent marks a healthy folder once (never when read-only) and reports the status in its manifest; the hub stores it, keeps "since" across repeats and ignores unknown values |
| Host health page and actions (phase 6) | `internal/hosthealth/tracker_test.go`, `internal/agentcore/healthactions_test.go`, `internal/agentcore/healthe2e_test.go`, `internal/tunnel/hosthealth_test.go`, `internal/hostservice/hosthealth_test.go`, `internal/clientcore/hosthealth_test.go` | This device's record: "since" kept across heartbeats and a restart, ignore lasting until the status changes, shares the hub dropped forgotten, the log trimmed to 2000 events. An unplugged drive shows unavailable since it went, offers no removal before the grace (the engine refuses one too), logs the change, and after the grace removes only the hub's record. Relink refuses a missing path, the wrong kind and another share's folder, approves the new folder, tells the hub, and isn't offered or sent to an older hub. "Use this folder" rewrites only the marker. File checks: ok, changed, replaced, a path leaving the share, a baseline from the hub's hash, a change kept until accepted (the hub then gets the new hash), single-file shares, nothing asked of an older hub. A rename inside the share is found as `moved` by its NTFS file ID on Windows (missing elsewhere), never followed out of the share, and followed on the hub only after a click. The hub lists only a machine's own unexpired links and tags, stores results on its own rows, and applies relink, remove and repoint only to its own shares. The service's and the bridge's routes (bridge header, errors passed through). End to end over the real tunnel and broker: the status reaches the hub, the file pass stores its results on the hub's link, and relink and removal (refused before the grace) change the hub's records, which are audited |
| Usage | `internal/usage`, `internal/agentcore/usage_test.go`, `cmd/hub/usage_routes_test.go` | Per-hub, per-day totals with save and reload; splitting a device cap; "my hosts" lists only your own machines. The agent counts each byte once per manifest, per hub, and the saved file reloads |
| Agent engine | `internal/agentcore` | Enrollment, the tunnel, reconnecting after the hub drops it, parking after max retries, the instance lock on Windows, and the lock holder's name and pid |
| Desktop tray | `client/internal/trayui` | Status icons and tooltip text, including refused machines |
| Window title | `client/windowmode_test.go` | "ourchive - <hub>": the label the hub was saved with, else the name it reports, else its address; "ourchive" with no hub in use |
| Taking over from `ourchive-agent` | `client/cliagent_test.go`, `client/cliagent_windows_test.go`, `client/service_stuck_test.go`, `internal/service`, `internal/clientcore/localagent_test.go` | An agent set to start at login and running beside the app: the app only reports it until asked; taking over removes its login entry (another program's and the app's own items stay), turns on the app's start at login, ends the agent and reconnects the app's sharing. A followed agent (newer, answering the socket) keeps running until sign-out; one started by hand isn't offered. A failure says why and keeps offering what's left. An agent holding the lock without answering is named, ended, and sharing goes to the app's own service over a real socket. On Windows, a real process named `ourchive-agent…` is found and ended by name, and `ping` is never ended as one. The bridge route needs the bridge header and refuses when there's nothing to take over |
| Thumbnails | `internal/vfs/thumbs_test.go` | At most half the CPUs (1 to 4) make thumbnails at once; a viewer that leaves while waiting never takes a slot; a freed slot goes to the next one |
| Device keys and key sign-in (phase 4) | `internal/devicekeys`, `internal/clientidentity`, `cmd/hub/client_identity_e2e_test.go`, `cmd/hub/web_signin_e2e_test.go` | The keyring signs in with its stored certificate (also after a restart) and refuses another device's key, a wrong hub key, plain http, a server certificate and another hub's certificate; a hub whose key changed gets no signature; an unreadable device secret is never replaced. The keeper signs in to certified hubs, keeps a fresh session and renews one ending within a day, leaves a hub the user signed out of alone until an explicit sign-in, backs off after a failure, signs in again (once a minute at most) when a hub refuses a session it handed out, and forgets removed hubs. Over a real socket: ensure, public keys, certify, sign-in (a hub's 403 comes back as a 403), the "keys" event, refresh and forget. End to end with a stand-in service: a locked identity signs in with the device key, a sign-out in the hub's UI survives an unlock until "Sign in with your identity", and a locked app still signs the browser in |
| Start at login (phase 4) | `internal/loginstart` | Windows, in a scratch registry key: the old `--background` item is replaced by `ourchive.exe --service`, once; another program's item is left alone; nothing is turned on when it was off; a copy of the app elsewhere doesn't count; Disable removes both. Linux (with a fake `systemctl`): the unit, `daemon-reload` and `enable` without `--now`, the old autostart entry removed, the autostart fallback without systemd, Disable never stopping the running service |
| Agent key in the OS store (audit L7) | `internal/securestore`, `internal/agentcore/config_test.go` | DPAPI round trip, a damaged blob refused, the plain fallback only where allowed; a hub config's node key sealed on disk and plain in memory, a plain config sealed on its first load, a key that can't be opened saying to connect again |

## Manual checks

These need a person, a real window or a real network. Each one says what to do and what you
should see. The first group is the most useful to do soon.

### Desktop app: identities (phase 3)

Use a fresh hub (`.\dev.ps1 -Fresh`) and the built app (`cd client; wails3 task build; .\bin\ourchive.exe`).
Quit any running Ourchive from the tray first: a second copy only hands off to the first.

1. **Create an identity.** Open "Set up or restore your identity", enter a profile, choose "Password and a secret key", and finish the 24-word check.
   - The phrase appears once, and the confirm step asks for three of the words.
   - The keep-unlocked question comes only after the wizard.
2. **Join with an invite link.** Create an invite on the hub's Admin page and paste `http://localhost:8080/join#<code>` into "Join with an invite".
   - The prompt shows what the hub will receive.
   - After joining you are signed in without a password.
3. **Restart while locked.** Choose "no" to keep-unlocked, then quit and relaunch.
   - You're still signed in to every hub through the session the background service saved, and "Your identity" shows the identity as locked. No "Your identity is locked" banner appears: it's only for a linked hub the app isn't signed in to and can't sign in to with this device's key.
   - To see it, sign out of a linked hub with a build from before phase 4's device keys (no `device.certs` yet), then start this build while locked. Unlocking with the password and secret key gives the device its certificates and signs you in on its own. Signing out after that doesn't bring the banner back (Background service checks 7 and 16).
4. **Keep unlocked.** Turn it on in "Your identity", then quit and relaunch. You should be unlocked and signed in at once.
5. **Join link from outside.** Run `ourchive://join?hub=http://localhost:8080&invite=<code>` with Win+R. The join prompt opens filled in, and nothing happens until you confirm.
6. **Link an existing web account.** Sign in with a hub password in the app, then press "Link" in the hub switcher. From then on the identity signs you in.
7. **Backup and restore.** Save a backup file, then restore it on another Windows user account (or another PC).
   - The restored app lists the same hubs.
   - The hub's Admin → member → identity view shows two devices.

### Desktop app: everyday use

1. **Sign-in screen.** On a hub you aren't signed in to, the top button is "Sign in with your browser".
   - In the compact window (for example after signing out) the screen fits without a scrollbar and shows no second logo. The password form opens from "Use this hub's password" and focuses the email field.
   - With the browser already signed in, approving there signs the app in.
   - While it waits, the button reads "Open your browser again".
2. **Open from the website.** On the hub's Contribution page in a browser, press "Open Ourchive app".
   - For a hub the app already has, the app switches to it.
   - For a new hub, "Add hub" opens filled in, and nothing is added until you press Add hub.
   - Cancel dismisses it.
   - With the app already running behind the browser, the app window comes to the front. If Windows still refuses, its taskbar button flashes until you click it.
3. **Connect this computer.** On Contribution, the "This computer" card connects it in the app with no command. "Connect another machine" is the secondary button, and its dialog (the install command) says it's for machines without the app.
   - Typing the name of one of your offline machines preselects "Reconnect <name>". After reconnecting, the machine keeps its shared folders.
   - **Another account.** Contribute this computer as one account, then sign in to the same hub in the app as a second account that has never contributed. The card says "Contributing for another account" and offers "Contribute for my account". One click (plus the form's confirm) connects it for the second account. The first account's machine stays listed but offline; nothing is deleted.
4. **Refused machine.** Delete this computer's machine on the hub's Contribution page.
   - The "This computer" card says the hub no longer has it and offers "Connect again". There is no "Retry now", since retrying can't succeed.
   - A notice "This computer was removed from <hub name>" has a "Connect again" button that goes to Contribution.
5. **Retry.** Stop the hub, then press "Retry now". The button reads "Connecting…" while each attempt runs, and the error names the hub without a long URL.
6. **Plain http elsewhere.** Add `http://192.168.1.20:8080` (any non-local address) as a hub.
   - It is refused with a message about https.
   - With `OURCHIVE_ALLOW_INSECURE_HUBS=1` set before starting the app, it is allowed.
7. **Icon.** At 100%, 125% and 150% display scaling, the title bar, taskbar and Alt+Tab show the Ourchive mark, crisp at small sizes.
8. **Top bar.** On every page, the ↑/↓ traffic sits in the top bar next to your account menu; its tooltip names the hub, its version and how many machines are connected. The page header has no "<hub> connected" tag. Below 960 px wide the traffic hides. With the hub stopped, the top bar shows "<hub> offline".
9. **Versions.** The bottom of the account menu shows "Hub v…" on the website, and "App v… · Hub v…" in the app (reading the default from `internal/version/version.go`, for example "v0.4.0"). Run an app built with `-ldflags "-X github.com/ourchive/ourchive/internal/version.Version=v0.0.1"` against a dev hub: the menu says "Versions differ", and a dismissible notice names both versions. (`-X main.version=…` has no effect.)
10. **First-run screen layout.** With no hubs added, "Connect to your archive" fits the 420×680 window without a scrollbar, and "Add hub" spans the full width.
11. **Menus stay inside the window.** In the compact window, open the hub switcher and the account menu, and expand everything in them (for example the identity details).
    - Each menu opens where it always has and doesn't move.
    - A menu that's too wide gets narrower; one that's too tall scrolls inside itself.
    - The window never grows a scrollbar because a menu is open. A long path or key in a dialog wraps instead of widening it.

12. **The app's own dialogs.** Rename and remove a passkey (account menu → Passkeys & Profile), remove a hub from the hub menu, and rename a file in Explorer. Each asks in the app's own dialog, never one titled "wails.localhost says". Escape, Cancel and a click outside change nothing; before something destructive, Cancel has the focus.
13. **Name and title.** The window title, taskbar and Alt+Tab read "ourchive - <hub>" (the hub's label, else its address) and change when you switch hubs; with no hub, just "ourchive". The tray, its menu ("Open ourchive", "Quit ourchive"), notifications, the folder picker's title and Task Manager say "ourchive", never "Ourchive". `.\client\scripts\add-start-menu-shortcut.ps1` names the Start menu entry "ourchive" and removes an old "Ourchive (dev)".
14. **Idle cost.** With the window open on Explorer and another app in front, Task Manager shows ourchive and its WebView2 processes near 0% CPU: the moving button highlights pause while the window isn't focused (and never run with Windows' "Animation effects" off). Open a folder with a few hundred photos or videos in grid view: at most 4 `ffmpeg` processes run at once (half the CPUs), and scrolling past a folder stops the ones it was waiting for.

### Restoring from the recovery phrase

1. On a second Windows user account, restore from the 24 words, then add the hub in the app. You're signed in without a password.
2. Your devices, on both installs, lists both app installs and any paired server; the server stays connected.

### Background service (phase 4)

Start the app from Explorer or your own terminal. A process started by some packaged (MSIX) apps gets a redirected `%LOCALAPPDATA%`, where the service socket fails with "connect: An invalid argument was supplied"; the window then logs "background service unavailable", while the service it started keeps sharing (and the agent lock) out of its reach. Check 9 below uses that.

1. **It starts with the window.** Quit any running Ourchive, rebuild, and start the app. Task Manager shows two `ourchive.exe` processes; `ourchive-agent status` answers `ourchive-service <version>`.
2. **A crash doesn't stop sharing.** End the window's process in Task Manager (the one with the window). Contribution on another computer still browses this computer's folders. Start the app again: it reconnects without a second service.
3. **Quit stops both.** Tray → Quit Ourchive. Both processes exit within a few seconds.
4. **Upgrade.** With the service running, start a newer build (one stamped as in "Versions" above will do). The log says it's restarting the service, and `ourchive-agent status` shows the new version.
5. **Sessions move to the service.** On the first start of this build, `client.log` says "hub sessions and the proxy run in the background service". `%USERPROFILE%\.config\ourchive\client\sessions.json` holds your sessions, and `state.json` no longer has a `sessions` entry. You're still signed in to every hub.
6. **Sign-ins survive a window crash.** Sign in to a hub with a password, end the window's process, and start the app again. You're still signed in, and the website's pages load without asking.
7. **Sign-out.** Sign out in the app. `sessions.json` marks that hub `signed_out` (no token), and switching back to it shows the sign-in screen, even for a hub linked to your identity. Quit and start the app again (or unlock the identity): it stays signed out until you press "Sign in with your identity" or sign in another way.
8. **A second launch only hands over.** With the app running, note the service's pid (`ourchive-agent status`), then run `ourchive://open` with Win+R. The window comes forward. In `client.log` the second process logs only its "starting" line, nothing about the background service, and the service's pid is unchanged.
9. **A service that doesn't answer.** Start the app from a terminal inside a packaged (MSIX) app, where the socket fails (see the note at the top of this section). Contribution's This computer card says Ourchive's background service isn't answering, with **Try again** and **Stop it and share from this window**.
   - Try again says it still isn't answering.
   - Stop it asks first, then the card shows this computer's status again. Task Manager shows one `ourchive.exe`, and `client.log` says "sharing runs in this window now".
10. **No log noise.** After a few minutes of using the app, `client.log` has no "suppressing panic for copyResponse error" lines.

Device keys, start at login and the tray (phase 4, finished 2026-11-29). Use a hub your identity is on, with keep-unlocked **off**.

11. **The tray belongs to the service.** Start the app. There is exactly one Ourchive tray icon; `service.log` says "tray shown by the background service" and `client.log` doesn't create a tray. End the window's process: the tray icon stays. Tray → Open Ourchive starts the window again, in front.
12. **Quit from the service's tray.** Tray → Quit Ourchive with the window open. Both processes exit within a few seconds, and the window doesn't start the service again (`client.log`: "the background service is quitting; closing the window too").
13. **Start at login starts the service.** Tick Tray → Start at login. `HKCU\Software\Microsoft\Windows\CurrentVersion\Run` has `Ourchive` = `"…\ourchive.exe" --service` and no `--background` entry. Sign out of Windows and back in: Task Manager shows one `ourchive.exe` (no window), the tray icon is there, and this computer's folders are reachable from another computer before you open the app. Untick it: the value is gone and sharing keeps running until Quit.
14. **The old login item moves over.** With a build from before this change, tick Start at login (the Run value ends in `--background`). Start this build once: `client.log` says "start at login now starts the background service instead of the window" and the value now ends in `--service`. With Start at login off, starting the app adds nothing.
15. **Sessions renew with the window closed.** Sign in with your identity, then end the window's process. In `%USERPROFILE%\.config\ourchive\identity\`, `device.certs` lists the hub (no secrets in it). Delete that hub's entry from `sessions.json` while the service runs (or wait out a session): within 5 minutes `service.log` says "signed in to … with this device's key", without the window or a password.
16. **Locked identity, still signed in.** Lock the identity, sign out in the app, then press "Sign in with your identity" on the sign-in screen. It signs in without asking to unlock. The "Your identity is locked" banner shows only for linked hubs the device can't sign in to by itself.
17. **A removed device is refused.** From another install's Your devices, remove this app install. Within a few minutes `service.log` logs "key sign-in to …: …" with the hub's refusal and a growing wait, and the app shows the sign-in screen.
18. **The agent key is sealed.** Open a config in `%USERPROFILE%\.config\ourchive\hubs\`: it has `private_key_sealed` and no `private_key`. `service.log` said "sealed the agent key in …" once for configs from before this change. The machine still connects.

### Folder approval

1. **Upgrade keeps shares.** Rebuild and restart the app on a computer that already shares folders. Contribution shows them as before, with no "Not approved" badge.
2. **A hub-pushed folder waits.** From the website on another computer, add a folder to this computer by typing its path. Contribution shows "Not approved on that machine", and the folder can't be browsed.
3. **Approve in the app.** On this computer, press **Approve on this computer…**. The confirm shows the full local path. Within about 10 seconds the badge goes and the folder can be browsed.
4. **Picking approves.** Add a folder with the folder picker on this computer. It's shared at once, with no badge.
   - The picker opens in front of the app, and clicking the app window while it's open leaves it in front. The same goes for the File… picker.
5. **CLI.** On a server, `ourchive-agent approve --hub <url>` lists the waiting folder; `ourchive-agent approve --hub <url> <path>` approves it.

### Host health

1. Share a folder from a USB drive or a second partition. After the next heartbeat (about 10 seconds), the folder holds a hidden `.ourchive-mount` file, and the hub's Explorer listing doesn't show it.
2. Unplug the drive. Within about 10 seconds, Contribution shows "Drive unavailable" on that folder (not "path not found on this machine"), with the detail as its tooltip. Plug it back in and the badge goes away.
3. Rename the shared folder. It shows "Folder missing". Rename it back and it's fine again.
4. Point a second share at the same folder. That share shows "Different folder", because the marker belongs to the first share.
5. On a read-only machine (`--read-only`), no marker is written, but statuses still show.

6. **Removal is only proposed after the grace.** A share that has been missing or unavailable for 7 days shows "Remove share…" in the app, never on the website. To try it without waiting, set the date back: `UPDATE mounts SET status_changed_at = '2000-01-01T00:00:00Z' WHERE name = '<share>'` in the hub's database. The button asks first and removes only the share; the folder on disk is untouched.

Nothing is removed automatically in any of these cases.

### Host health page (phase 6)

The app's **Host health** tab (only in the app, only on a computer that shares). It reads this computer's own record, so it covers every hub at once. Without a USB drive, `subst T: C:\Users\<you>\OurchiveTest\drive` gives a drive letter to share from, and `subst T: /d` unplugs it.

1. **Unplugged drive (phase 6's "done when").** Share a folder from `T:`. Unplug it (`subst T: /d`). Within about 10 seconds the page shows it **Drive unavailable since** the time you unplugged it, with no **Remove share…** button, and "Removing it is offered from …" a week later. The event log shows "OK → Drive unavailable". Restart the app (Tray → Quit, start again): the time stays the same. Plug it back in: it's OK again, and the log says so.
2. **Removal after the grace.** Set `missing_grace = "1m"` under `[hosts]` in `preferences.toml`, unplug again and wait a minute. **Remove share…** appears; it asks first, the share disappears from the hub, the log says nothing on the disk was touched, and the folder is still there. Set the grace back.
3. **Relink.** Rename a shared folder. It shows **Folder missing** with **Relink…**. Relink it to the renamed folder: Contribution shows the new path at once, the share is OK within a few seconds, and the folder is approved (no "Not approved" badge). Relinking to a folder that belongs to another share is refused with a message.
4. **Use this folder.** Copy another share's `.ourchive-mount` into a shared folder (show hidden files). It shows **Different folder**. **Use this folder…** asks first, then it's OK, and only the marker file changed.
5. **Ignore.** Ignore a problem: it stops being highlighted and the count at the top drops. It's flagged again once the status changes.
6. **File checks.** Make a share link to a file in a shared folder. Press **Check files now**: "Files checked just now". Edit the file and check again: it's listed under "Files this hub points to" as **Changed**; **Accept the change** clears it. Rename the file inside the same shared folder and check again: on Windows it shows **Moved** with the new path, and **Follow the move…** makes the share link open the file at its new place. On macOS or Linux it shows **File missing**.
7. **Older hub.** Against a hub without this version, the page says Relink and Remove aren't offered, and shows no such buttons.
8. **Files on disk.** `%LOCALAPPDATA%\Ourchive\logs\host-health.jsonl` holds the same events, one JSON object per line. `%USERPROFILE%\.config\ourchive\host-health.json` holds the record.

### Usage

1. Download a large file from one of your machines in Explorer. Within about 10 seconds, that machine's card in Contribution shows "Today …" growing, and the tooltip splits it into up and down.
2. Quit and restart the app (or `ourchive-agent run`). The numbers carry on from where they were, because `~/.config/ourchive/usage.json` is saved at most once a minute, so up to a minute can be lost.
3. `GET /api/me/hosts/usage` while signed in lists your machines with `usage`, plus summed `totals`.

### Command-line agent

1. **Status over the local socket.** With the app running (or `ourchive-agent run`), run `ourchive-agent status`.
   - It prints the service, its version and pid, and one line per hub.
   - `--json` prints the same as JSON.
   - With neither running, it says no service is running.
2. **Enrolling over plain http to another computer** fails before any network call: `ourchive-agent enroll --hub http://example.com --token x`.
3. **The app takes over from it.** On a computer where `ourchive-agent service install` ran before the app (a console window opens at sign-in), start the app.
   - Contribution shows an "ourchive-agent on this computer" card saying it starts at every sign-in and, if it's running, that it runs beside the app (or holds the sharing). Nothing has changed yet: `Get-ItemProperty HKCU:\Software\Microsoft\Windows\CurrentVersion\Run` still lists `OurchiveAgent`.
   - Press **Use the app instead** and confirm. The card says what happened. `OurchiveAgent` is gone from the Run key, `Ourchive` (`ourchive.exe --service`) is there, no `ourchive-agent` process runs, and the shares are as before.
   - Sign out of Windows and back in: no console window opens, and `ourchive-agent status` answers `ourchive-service`.

### Moving machines onto key sign-in

1. **This computer.** With this computer contributing to a hub through a token, from before this change, unlock your identity in the app.
   - Within a few seconds the app log (`client.log`) says "this computer now signs in to … with a key from your identity".
   - Your devices lists it as "<machine name> · This computer's sharing". Its Remove warning says it's this computer's own sharing.
   - Nothing reconnects, and the shared folders stay.
2. Restart and unlock again: nothing more happens, because the key is already linked.
3. **Remove** that Server in Your devices. "This computer" becomes refused. Unlocking again does **not** bring it back.
4. Press "Reconnect this computer". It reconnects with a new key, and the next unlock links it again.
5. **A server enrolled with a token:** run `ourchive-agent pair --hub <url>` on it and approve the code in the app. It prints "Moved machine … onto key sign-in" and keeps its node and folders.

### Server pairing ("Add a server")

You need a hub and an app whose identity has joined that hub. A second computer is best. On the
same PC, pass `--config` so the app's own connection to that hub isn't overwritten. Also quit the
app before `run`, because only one copy of the agent runs at a time.

```powershell
go build -o ourchive-agent.exe ./cmd/agent
.\ourchive-agent.exe pair --hub http://localhost:8080 --name nas --config $env:TEMP\nas.json
```

1. It prints a pairing code and a fingerprint, then waits.
2. In the app, open Contribution → **Add a server**.
   - It shows the `pair` command for this hub.
   - Enter the code. The next step shows "nas" and the **same fingerprint**.
   - Approve it.
3. Within a few seconds the command prints "Paired: added machine "nas"". Contribution lists "nas" after a refresh.
4. Run `pair` again with a new code: it prints "Paired again" with the same node ID, and no second machine appears.
5. `.\ourchive-agent.exe run --config $env:TEMP\nas.json` connects, and "nas" shows as connected.
6. Without an identity on the hub, the dialog explains why and offers "Use an install command instead".

7. **Devices.** Contribution shows "Your devices on <hub>": this app (marked "this app", no Remove button) and "nas" as a Server, each with its fingerprint.
   - Remove "nas" and confirm. The running `ourchive-agent run` stops with "no longer accepts this server", and "nas" goes offline. Its folders are untouched.
   - With the identity locked, the card asks you to unlock instead of listing.

### Website sign-in with the app

Start the dev hub with `.\dev.ps1 -BuildWeb`, and use an app whose identity is linked to `http://localhost:8080`. If the app only knows `http://localhost:5173`, add `localhost:8080` too.

1. **From the app.** In the hub menu, press the open-in-browser icon beside the hub. The default browser opens `http://localhost:8080` already signed in, with no password or passkey, and the address bar shows `/` (no `code=`).
2. **From the website.** In a browser that has never used the app, open `http://localhost:8080` signed out. The sign-in page shows email and password first. **Other ways to sign in** holds **Sign in with the Ourchive app**, then passkeys and SSO if the hub has them.
   - Press **Sign in with the Ourchive app**. The app comes forward and asks **Sign in to the website?**, naming the hub. Confirm it.
   - The browser lands signed in, and the original tab goes on by itself within a couple of seconds.
3. **App first afterwards.** Sign out in that browser. The sign-in page now shows **Sign in with the Ourchive app** first, then "or use this hub's password", then the form, then **Other ways to sign in**.
4. **Another default browser.** Press the button in a browser that isn't the default. The default browser is signed in instead, and the waiting text says so.
5. **No app.** With the app quit and its `ourchive://` registration removed (or on a computer without it), press the button. After about 3 seconds the page says "Don't have the app?" with the hub's download, if it hosts one.
6. **Unknown or unlinked hub.** Remove the hub from the app, then press the button on the website. The app explains that it doesn't have the hub and opens nothing.
7. **A forwarded link is refused.** In the app's log or with a breakpoint, copy an `/auth/app?code=…` link and put it in a page on another origin as a plain link. Clicking it lands on the sign-in page with "this sign-in link only works when the Ourchive app opens it". Opening a fresh link by pasting it into the address bar works.
8. **Revoking signs the browser out.** As an admin, revoke the app's device for the member. The browser it signed in is signed out on its next request.

### Website sign-in and passkeys

1. **No passkey prompt you didn't ask for.** In a browser that has never used a passkey on the hub, open the sign-in page and click around, switch Dark/Light: no passkey or "security key" window opens. "Sign in with passkey" still opens one.
2. **Passkey autofill.** Sign in once with "Sign in with passkey" (or save a passkey under Passkeys & Profile). From then on, that browser's sign-in page suggests the passkey in the email field, and it asks only once per visit.
3. **Forgetting.** Remove the account's last passkey under Passkeys & Profile. The sign-in page in that browser stops offering passkeys on its own.

### Hosted hub

1. **HSTS.** After deploying, `curl -sI https://<your hub>/ | Select-String Strict-Transport` shows `max-age=31536000`.
2. **Loopback binding (systemd installs).** `ss -ltnp | grep 8080` on the server shows `127.0.0.1:8080`, not `0.0.0.0:8080`.

## Not tested anywhere yet

- **macOS and Linux builds of the app.** There is no keep-unlocked on either yet (no Keychain or Secret Service). The service socket and host-health volume IDs are only exercised on Windows here.
- **The macOS app icon.** `client/build/appicon.icon` was updated, but `Assets.car` is only rebuilt by a build on a Mac.
- **The bridge pairing routes** (`/_client/hubs/{id}/pairing/*`) and the Add a server dialog on their own. The manager methods behind them are tested end to end; the dialog is a manual check.
- **The app serving the service socket.** It's wired, but only the CLI path and the socket itself are tested.
- **Finding a moved file on macOS and Linux.** It isn't built: Linux needs `CAP_DAC_READ_SEARCH` to open a file by handle, and macOS's `/.vol` lookup isn't wired up, so a moved file shows as missing there.
- **The Host health page in a browser test.** There is no web test runner; the page is a manual check, and its routes and actions are tested in Go.
- **Mobile builds**, which are still previews.
