<p align="center">
  <img src="docs/assets/ourchive-banner.svg" alt="Ourchive" width="100%" />
</p>

<p align="center">
  <a href="docs/architecture.md">Architecture</a> ·
  <a href="docs/deployment.md">Deployment</a> ·
  <a href="docs/client.md">Desktop app</a> ·
  <a href="docs/agent.md">Agent</a> ·
  <a href="docs/converter.md">Converter</a> ·
  <a href="docs/security.md">Security</a> ·
  <a href="docs/testing.md">Testing</a>
</p>

Ourchive is a shared archive for a small group: friends, a club, a family. Instead of paying for
cloud storage, everyone lends some disk space from computers they already own, like a desktop, a
laptop or a NAS. A small server called the hub ties it together. It keeps the accounts and
permissions and serves one website where the group can browse, search, preview and download
everything that's been shared.

The hub doesn't store your files and keeps no index of them. When you open something, the request
goes to the machine that has it, and the data comes straight from there to your browser. That keeps
the hub cheap to run, and each owner decides what leaves their machine.

Groups are invite-only, and there's no central Ourchive server. Each group runs its own hub.

## What it does

- **One place for everyone's files.** Browse, search, preview, rename, upload and download across
  every shared folder. A file is only reachable while the computer sharing it is switched on.
- **Direct transfers.** Downloads, uploads and folder zips go straight between your browser and the
  machine holding the files over WebRTC; the hub only passes a small handshake. When a direct
  connection can't be made, the hub relays the transfer, within limits the admin sets.
- **Transfers that survive a bad connection.** Downloads pick up where they stopped. Uploads land in
  a temporary file and only replace the real one once they're complete and checked.
- **Share links** on their own domain (for example `s.example.com`), with optional passwords, view
  limits and expiry, and proper previews when you paste them into a chat.
- **A converter.** Video, audio and images convert with ffmpeg on a member's GPU when one is online.
  Documents go through LibreOffice or Pandoc, and simpler conversions run in your browser.
- **Accounts for small groups.** Invites (with a record of who invited whom), groups, per-folder
  permissions, announcements and an audit log. People sign in with a password, a passkey, any
  OpenID Connect provider, or the desktop app.
- **Owners stay in charge.** A machine only shares folders its owner approved on that machine, it
  can be read-only, and the hub can't reach anything outside those folders. Ourchive never removes
  anything on its own; it asks first.

## The desktop app

The app is the same website in a window, plus the parts that belong on your own computer. Windows
is the main platform. macOS and Linux builds work but get much less testing.

- It shares this computer from the tray. Sharing runs in a background service, so closing the
  window, or the window crashing, doesn't stop it.
- It holds your **Ourchive identity**. You create it once and back it up with a 24-word recovery
  phrase. The app derives a different key for every hub, so hubs can't tell it's you unless you
  give them the same name or email. Joining a hub is "paste the invite, confirm", and you don't
  need a password for each hub.
- It can sign you in to a hub's website: press "Sign in with the Ourchive app" on the sign-in page,
  or "Open in your browser" in the app. This is the newest part and the least tried.
- It lists your devices: every app install and server on your identity. Removing one locks it out
  of every hub. A headless server (a NAS, a VPS) joins with a pairing code from
  `ourchive-agent pair`.
- It watches the drives you share. If one is unplugged or a folder disappears, it says so and waits
  for you instead of removing anything.
- It counts traffic per hub and can cap this computer's total upload speed.

Phone builds exist but are previews. They can browse, but they can't share, because phones don't
keep apps running in the background.

## Running a hub

You need a small VPS and two domain names pointing at it, one for the site and one for share links
(say `archive.example.com` and `s.example.com`). The hub mostly passes small messages, so a 1 GB
server is enough for a small group. [docs/deployment.md](docs/deployment.md) has sizing, every
setting, and a bare-metal (systemd) setup.

With Docker Compose, which also starts Caddy to handle HTTPS:

```bash
git clone https://github.com/kevinaliyev/ourchive.git && cd ourchive
cp .env.example .env    # set OURCHIVE_APP_DOMAIN and OURCHIVE_SHARE_DOMAIN
docker compose up -d --build
```

Then open the site and create the first admin account. It asks for a setup code that the hub
prints at startup: `docker compose logs hub | grep "setup code"`.

**Already running Caddy, nginx or another proxy on ports 80 and 443?** Then the bundled Caddy
container can't start. Add a `docker-compose.override.yml` next to `docker-compose.yml`:

```yaml
services:
  hub:
    ports:
      - "127.0.0.1:8080:8080"
  caddy:
    profiles: ["bundled-caddy"]
```

Point both domains at `127.0.0.1:8080` in your proxy. Turn off response buffering so live updates
and large downloads stream (in Caddy that's `flush_interval -1`; see
[deploy/Caddyfile](deploy/Caddyfile)).

To update:

```bash
git pull && docker compose up -d --build
```

Everything the hub keeps is in `./data`: the database, the thumbnail cache and `hub_identity.key`.
Back up the whole folder. If the key is lost, the hub starts with a new identity, and apps that
joined it will refuse to connect to it.

## Adding a machine

- **A computer you use:** install the desktop app (your hub's Contribution page has the download),
  then go to **Contribution → This computer → Contribute this computer**.
- **A server or NAS:** open **Contribution → Connect a machine** on the hub. It gives you a one-line
  install command for Windows or macOS/Linux with your hub and a fresh token filled in. The command
  downloads the agent from your hub, enrolls it and sets it to start at login. If you have the app,
  `ourchive-agent pair` together with "Add a server" in the app does the same without a token.

Nothing is shared until you pick folders. The app asks you to approve each one, and on a server
`ourchive-agent approve` lists the folders waiting for you. Add `--read-only` when enrolling to keep
the hub from changing anything on that machine. [docs/agent.md](docs/agent.md) covers the rest of
the command line.

## How a download travels

```mermaid
flowchart LR
    Browser["Browser or app"]
    Hub["Hub (VPS)<br/>accounts, permissions, thumbnails"]
    Agent["Member's computer<br/>shared folders"]

    Browser <-->|"sign-in, listings, small handshake"| Hub
    Agent -->|"keeps an outbound connection open"| Hub
    Browser <==>|"file data, directly (WebRTC)"| Agent
```

Members' computers never need an open port. They keep an outgoing connection to the hub, and direct
transfers get through home routers with WebRTC's usual NAT traversal, so nobody has to set up port
forwarding. [docs/architecture.md](docs/architecture.md) goes through the details.

## Development

You'll need Go 1.26 and Node 22. The desktop app also needs [Wails](https://wails.io) v3 (the
`wails3` command) and, on Windows, WebView2. Windows and PowerShell are the main setup:

```powershell
.\dev.ps1              # hub on :8080 and the website with live reload on :5173
.\dev.ps1 -Fresh       # start with an empty hub (moves ./data aside)
.\dev.ps1 -BuildWeb    # build web/dist first; the app's browser sign-in opens :8080
```

Plain `http://` is only accepted for a hub on your own computer. To try the app or agent against a
dev hub elsewhere on your network, set `OURCHIVE_ALLOW_INSECURE_HUBS=1`.

```powershell
go test ./...                    # hub, agent and shared packages
npm --prefix web run build       # typecheck and build the website
```

The desktop app is its own Go module, so its commands run inside `client/`:

```powershell
cd client
.\scripts\bootstrap-build-assets.ps1   # once, generates client/build
go test . ./internal/...
wails3 task build                      # or: wails3 task dev
```

[docs/testing.md](docs/testing.md) lists what the tests cover and the checks that still need a
person. [docs/client.md](docs/client.md) explains building the app.

**Versioning & Releases.** The hub, agent, and app share one default version in
[internal/version/version.go](internal/version/version.go). Docker builds and local build scripts
read it automatically (you can still override it with
`-ldflags "-X github.com/ourchive/ourchive/internal/version.Version=v0.4.0"` or
`--build-arg OURCHIVE_VERSION=v0.4.0`).

- **Desktop app:** push a `client-v*` tag (e.g. `client-v0.4.0`) to run
  [build-client.yml](.github/workflows/build-client.yml). Set
  `OURCHIVE_CLIENT_RELEASE_REPO=owner/repo` on the hub so its **Get the app** button serves the
  newest published `client-v*` release.
- **Headless agent:** push a `v*` tag (e.g. `v0.4.0`) to run
  [release-agent.yml](.github/workflows/release-agent.yml), which builds and signs agent binaries
  for each platform. Signing needs repository secrets `OURCHIVE_SIGNING_PUB_B64` and
  `OURCHIVE_SIGNING_KEY_B64`, generated with `go run ./scripts/signhash -new`.

## Where things are

| Path | What's there |
| :--- | :--- |
| `cmd/hub` | The hub: HTTP API, website hosting, and the tunnel broker machines connect to |
| `cmd/agent` | `ourchive-agent`, the command-line agent for servers and NAS boxes |
| `client/` | The desktop app (Wails v3), a separate Go module with platform build assets in `client/build/` |
| `internal/` | Shared Go packages: agent engine (`agentcore`, `vfs`, `compute`, `tunnel`), auth/identity (`auth`, `identity`, `clientidentity`, `devicekeys`, `handoff`), hub/client runtime (`db`, `shares`, `clientcore`, `hubsession`, `hostservice`, `version`) |
| `pkg/protocol` | Wire types shared between hub, agent, and desktop client |
| `web/` | The website and desktop app UI (React, TypeScript, Vite) |
| `deploy/` | A Caddyfile and systemd unit for running the hub without Docker |
| `scripts/` | Cross-platform agent build scripts and release hash signer (`signhash`) |
| `.github/workflows/` | CI and release pipelines for the desktop app (`build-client.yml`) and agent (`release-agent.yml`) |
| `docs/` | Architecture, deployment, client, agent, converter, security, and testing guides |

## License

Ourchive is free software under the [GNU Affero General Public License](LICENSE), version 3 or any
later version. You can run it, change it and share it. If you run a modified hub for other people,
you have to offer them the source code of your version.
