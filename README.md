# TailConnect

<!--
  Public v1.0 Proof-of-Work Badges (uncomment once repo is public and stats.tailassist.dev is live):
  [![Latest Release](https://img.shields.io/badge/dynamic/json?url=https%3A%2F%2Fstats.tailassist.dev%2Fpublic-stats.json&query=%24.github.latest_version&label=release&color=0ea5e9&style=flat-square)](https://github.com/itsarvinddev/tailconnect/releases)
  [![Total Downloads](https://img.shields.io/badge/dynamic/json?url=https%3A%2F%2Fstats.tailassist.dev%2Fpublic-stats.json&query=%24.github.total_downloads&label=downloads&color=10b981&style=flat-square)](https://github.com/itsarvinddev/tailconnect/releases)
  [![Active Installs (30d)](https://img.shields.io/badge/dynamic/json?url=https%3A%2F%2Fstats.tailassist.dev%2Fpublic-stats.json&query=%24.installs.mau_30d&label=active%20installs%20(30d)&color=6366f1&style=flat-square)](docs/telemetry.md)
  [![Direct P2P Rate](https://img.shields.io/badge/dynamic/json?url=https%3A%2F%2Fstats.tailassist.dev%2Fpublic-stats.json&query=%24.sessions.direct_p2p_pct&suffix=%25&label=direct%20P2P&color=22c55e&style=flat-square)](docs/telemetry.md)
-->

> **Status:** Private repository under active development (planned open-source release at `v1.0`).

**TailConnect** is a serverless, zero-CLI remote desktop and integrated Meet application built on **embedded Tailscale (`tsnet`)** and **WebRTC (`pion/webrtc/v4`)**.

TailConnect was previously called **TailAssist**. Existing installations keep their settings and device identities. The `tailassist-agent` command, `TAILASSIST_*` environment variables and release filenames still use the original name. New installations check for updates in the [TailConnect repository](https://github.com/itsarvinddev/tailconnect/releases).

No central relay account, no port forwarding, no terminal commands for end users. Each host runs a single self-contained binary (headless agent or desktop app) that brings its own Tailscale node, peer identity verification (`WhoIs`), WebRTC media engine (1-on-1 or 3–6 person Mini-SFU), and embedded web UI for browser guests.

## Core Capabilities

- **Remote Desktop & Audio:** Hardware-accelerated H.264 & VP8 screen capture (Wayland ScreenCast Portal + PipeWire & X11 VAAPI/NVENC on Linux, AVFoundation/VideoToolbox on macOS, DXGI/GDI MediaFoundation on Windows) with proportional multi-monitor picking, dual-codec live WebRTC renegotiation, and native PipeWire/PulseAudio/macOS/Windows desktop audio with per-app echo exclusion.
- **Zero-Trust Input Control:** HID scancode injection guarded by a host-side `PermissionGuard` (view-only by default, explicit host grant/revoke, multi-monitor virtual-desktop coordinate remapping, touch trackpad/zoom viewer UX, and instant `Ctrl+Alt+Shift+Backspace` panic cut).
- **Integrated Meet (1-on-1 & Small Group):** Host-embedded Pion Mini-SFU with glare-free SDP renegotiation supporting 3–6 simultaneous voice/video participants, active-speaker detection, and persistent Meet audio playback without external media servers.
- **Presence & Chat:** Real-time room chat and participant presence backed by Tailscale `WhoIs` identity (or Host Approval Gate for guest browser users) plus native OS desktop notifications for knocks, file offers, and panic cuts.
- **Safe Clipboard Sync:** Automatic two-way OS clipboard watching with SHA-256 loop prevention, sensitive password-manager skip flags, and configurable payload caps.
- **Resumable File Transfer:** Room-scoped DataChannel/WS transfer offers + resumable HTTPS chunked upload/download with SHA-256 integrity verification and drag-and-drop UI.
- **Native Desktop Packaging & Verified Updates:** Zero-CGO reproducible packaging for Linux (`.deb`, `.tar.gz`, `systemd --user`, `udev` rule), macOS (`TailConnect.app`, `.dmg`, Hardened Runtime entitlements), and Windows (`.zip`, `PerMonitorV2` manifest, zero-UAC PowerShell/NSIS installer), plus SHA-256 verified `update-manifest.json` checks and a Host Readiness diagnostics checklist.
- **Two Zero-CLI Connection Modes:**
  1. **Private Tailnet:** Embedded `tsnet.ListenTLS` with automatic `WhoIs` verification, direct-IP `:80` fallback + `127.0.0.1` loopback proxy to bypass broken OS DNS (e.g. NextDNS), and optional Tailscale REST API v2 `device-invites` for one-click cross-tailnet sharing.
  2. **Guest Browser Meet / Support:** On-demand temporary `tsnet.ListenFunnel` serving signaling + web UI behind a random room token, 6-digit PIN, and Host Approval Gate popup, then upgrading to direct WebRTC P2P.

## Temporary file storage

The agent and desktop app reserve the full offered size when an upload starts.
By default, staging allows 8,192 records and 16 GiB of payload or the configured
single-file maximum, whichever is larger. Idle uploads expire after one hour.
Completed temporary copies expire after 24 hours. Active readers keep their
files open, and expiry leaves files delivered to user folders intact.
Restarting the host ends the transfer history and clears verified orphan stages.
Keep a separate data directory per running host. A second process using the
same directory disables file transfers and logs a warning.

See [the environment settings](.env.example) to adjust these limits. The
[storage and recovery notes](docs/benchmarks/2026-12-13/scaling.md#storage-and-recovery)
cover filesystems without hard links and existing installations.

## Saving shared files

When the browser offers a file picker, Save streams to your chosen file and
supports cancellation in the session. Otherwise the browser download manager
handles the file. Use the browser to check progress or cancel. If that transfer
fails, click Save again for a new one-use authorization. This path requires a
host with download ticket support.

## Feature audit

See the [feature audit and remaining release gates](docs/feature-audit-2026-12-11.md),
[hardware measurements](docs/benchmarks/2026-12-11/report.md),
[critical-path benchmarks and complexity analysis](docs/benchmarks/2026-12-13/report.md),
[viewer queues, transfer limits and stress tests](docs/benchmarks/2026-12-13/scaling.md),
[recovery, browser saves and platform results](docs/benchmarks/2026-12-13/recovery.md),
[video memory, keyframe latency and transfer pacing](docs/benchmarks/2026-12-13/memory.md),
and [two-hour soak, recovery and concurrent downloads](docs/benchmarks/2026-12-13/endurance.md).

Added capabilities include opt-in LAN/VPN HTTPS access, private-link rotation,
macOS virtual displays and mode matching, hardware HEVC negotiation, rich clipboard
and copied-file downloads, three file drop destinations, compact input, Wake-on-LAN,
display CLI commands, optional Mac/Windows secure-desktop services, verified Windows
virtual-driver setup, and verified in-place updates with startup rollback. New host
controls are translated across all nine locales. Services and driver setup require
explicit local OS approval. Native Windows testing and signed/notarized release
validation remain open; see the audit before treating these paths as release-verified.

## Monorepo Layout

```text
tailassist/
├── apps/
│   ├── agent/         # Headless Go daemon/CLI (--dev-local works out of the box)
│   ├── desktop/       # Wails v3 desktop shell (//go:build wails + clean fallback)
│   ├── site/          # Public product website and interactive demo
│   └── web/           # React + TypeScript + Tailwind CSS v4 + Vite UI
├── packages/
│   └── protocol/      # @tailassist/protocol shared TypeScript wire types
├── internal/
│   ├── config/        # Typed runtime config, paths, env overrides, defaults
│   ├── protocol/      # Go wire structs + JSON validation mirroring packages/protocol
│   ├── tailnet/       # tsnet Node interface, WhoIs, ListenTLS/Funnel, device-invites, LocalDev
│   ├── signaling/     # Room + PIN + Host Approval Gate state machine & HTTP/WS API
│   ├── rtc/           # WebRTC PeerConnection, Host Mini-SFU & DataChannel router
│   ├── capture/       # Cross-platform screen/audio capture (Wayland Portal, PipeWire, VAAPI/H.264, IVF)
│   ├── input/         # HID injectors, multi-monitor coordinate mapping & PermissionGuard
│   ├── clipboard/     # Two-way OS clipboard syncers & SHA-256 LoopGuard
│   ├── files/         # Transfer offer/approval manager + resumable SHA-256 transfers
│   ├── notify/        # Cross-platform OS desktop notifications (D-Bus, osascript, WinRT toast)
│   ├── updater/       # Verified release download, update transaction and rollback
│   ├── storage/       # SQLite repository & schema.sql
│   ├── telemetry/     # Privacy-first proof-of-work telemetry (zero PII, monthly rotating hash)
│   └── webui/         # Dual-mode embed (!embedui fallback, embedui embeds dist/)
├── services/
│   └── stats-worker/  # Self-hosted Cloudflare Worker + D1 public stats collector ($0/mo)
├── docs/              # Architecture, protocol, telemetry specification, and MVP roadmap
└── scripts/           # Full verification scripts
```

## Product website

Run `bun install` and `bun run dev:site` at the repository root, then open
[the site](http://127.0.0.1:5174/). Select either computer in the landscape
to try the session controls in the default Pointer T theme. The demo simulates sessions locally
using illustrations and a sample file. It runs independently of the Go agent.
The artwork responds to scrolling and pointer movement and respects the
visitor’s reduced motion setting.

Run `bun run build:site` to generate the static website in `apps/site/dist/`.
Serve this directory at the root of a domain. The build includes pre-rendered
HTML and local fonts and images.

The development site automatically finds the latest complete set of installers
and archives under `dist/<version>/` at startup. It checks all ten packages
against `SHA256SUMS.txt` and serves just those files and their checksums.

For a static site with downloads, run
`TAILASSIST_DOWNLOAD_VERSION=0.2.18 bun run build:site` using the version you
intend to share. This copies the selected release into `apps/site/dist/downloads/`.
Without an explicit version, production builds keep local packages private and
show preview availability or the public HTTPS signup link from `VITE_TAILASSIST_URL`.

## Quickstart

### Homebrew (macOS)

Install the signed macOS desktop bundle via the Homebrew cask formula in [`packaging/homebrew/tailassist.rb`](packaging/homebrew/tailassist.rb):

```bash
# Install directly from a local checkout
brew install --cask packaging/homebrew/tailassist.rb

# Or via Homebrew tap
brew tap itsarvinddev/tailconnect https://github.com/itsarvinddev/tailconnect
brew install --cask itsarvinddev/tailconnect/tailassist
```

### Prerequisites

- **Go** (1.24+; tested with Go 1.27)
- **Bun** (1.2+; used for JS/TS workspaces and Vite builds)
- **GNU Make**

### Install & Verify

```bash
# 1. Install frontend workspace dependencies
bun install

# 2. Run linters (go vet + Biome)
make lint

# 3. Run unit tests (go test -race + TypeScript typecheck)
make test

# 4. Build web UI into internal/webui/dist and compile embedded Go binaries
make build
```

### Run Locally (`--dev-local`) or with Embedded Tailscale (`tailnet`)

```bash
# Option A: Fast offline local dev (embedded React dashboard, telemetry off by default)
./bin/tailassist-agent --dev-local --addr 127.0.0.1:7443

# Option B: Zero-CLI Embedded Tailscale (tsnet) mode
# Opens local Host Dashboard immediately at http://127.0.0.1:7443 for one-click
# Tailscale SSO login, then automatically activates Private Tailnet ListenTLS,
# peer discovery, DNS-bypass loopback proxy, and on-demand Guest Funnel.
./bin/tailassist-agent --dev-local=false --hostname my-workstation

# Option C: Develop frontend with Vite HMR + live Go backend
make dev-agent   # terminal 1 (127.0.0.1:7443)
make dev-web     # terminal 2 (http://127.0.0.1:5173, proxies /api to :7443)
```

Open `http://127.0.0.1:7443` (or `:5173` during frontend HMR) to inspect the TailConnect Host Dashboard, create rooms with 6-digit PINs, simulate guest join requests, and exercise the Host Approval Gate.

### Using meeting and remote session windows

The desktop app opens calls in a separate window when the desktop shell is available.
Use the title bar and edges to move and resize it. The dashboard shows connecting
calls and the microphone, camera and screen sharing state for each active call.
Choose **Return to call** to bring a session forward. Browser guests stay in their tab.

- In fullscreen, move the pointer to the top or bottom edge, or tap the picture,
  to reveal the controls. Use **Hide controls** to clear them immediately.
- Drag the presenter’s camera out of the way, or hide it and choose
  **More → Show floating camera** to restore it. Shared audio starts on where
  supported. If the browser blocks audio, use the on-screen playback prompt.
- **More → Stream quality** sets a ceiling. Compare the target with the received
  frame rate in **Stream stats**. Screen capture in browsers tops out at 60 fps.
  Ultra needs a capable native capture device, display, encoder and network.
  A relay can lower the target to keep audio and input responsive.
- Both sides can open **Stream stats → Copy diagnostics for AI**. The report
  contains recent technical measurements. If clipboard access is blocked,
  select and copy the displayed report. Review it before sharing it.

## Firewall & Tailscale Grants (TCP + UDP)

TailConnect splits control signaling and live desktop media across TCP and UDP:

- **Signaling & Web UI (TCP):** Private Tailnet HTTPS uses `tcp:443` (with `tcp:80` direct-IP fallback), the local host agent uses `tcp:7443`, opt-in **Direct Network (LAN / VPN TLS)** uses `tcp:7444`, and on-demand Guest Funnel uses `tcp:8443`.
- **Live Desktop Video, Audio & HID Media (UDP):** WebRTC establishes a peer-to-peer connection over ephemeral **UDP (`udp:*`)** ports between viewer and host. If a restrictive Tailscale ACL or host firewall allows TCP but blocks UDP, the web UI will load normally while live video stays stuck in `connecting` / `ICE: checking`.

### Scoped Tailscale Grants Example

If your tailnet uses least-privilege `grants` instead of permissive default rules, allow both signaling TCP (`tcp:443`, `tcp:7443`) and ephemeral WebRTC `udp:*` from viewers to TailConnect hosts:

```json
{
  "grants": [
    {
      "src": ["group:remote-viewers"],
      "dst": ["tag:tailassist-host"],
      "ip": ["tcp:443", "tcp:7443", "udp:*"]
    }
  ]
}
```

> **Direct Network (LAN / VPN TLS):** When using Direct Network outside Tailscale, allow inbound `tcp:7444` (HTTPS signaling/UI) and peer-to-peer ephemeral `udp:*` (WebRTC media) on the host firewall (macOS Application Firewall, Windows Defender Firewall, or Linux `ufw`/`nftables`).

## Zero-Account WAN P2P (Opt-In Tailcat Mode)

For peer-to-peer remote access across home/office NATs **without a Tailscale account, Tailscale Funnel, or router port forwarding**, TailConnect includes opt-in [`tailscale/tailcat`](https://github.com/tailscale/tailcat) transport (WireGuard + `magicsock` NAT hole-punching + DERP bootstrap + embedded host-restricted TURN relay):

- **Safe for anyone / strangers (default — `Approval required`):** Click **Share P2P Code** on the Home screen (or run `tailassist-agent tailcat on`). Anyone who pastes your `tc…` code into TailConnect's **Join** box knocks in `pending_approval` mode — you click **Allow Control** (1-click approve + auto screen share) or **Admit (View Only)**, and Panic Cut revokes everything instantly.
- **Unattended self-machines (no Tailscale account needed):** Switch Tailcat to **Unattended (My devices)** (or `tailassist-agent tailcat unattended` / `--tailcat-unattended`). TailConnect persists the machine's WireGuard keypair across restarts so its `tc…` address stays stable, and automatically bookmarks it in **Saved P2P Computers** for 1-click **Remote Access** next time.

```bash
# On the host
tailassist-agent tailcat on            # Safe default: guests knock for Host Approval
tailassist-agent tailcat unattended    # Optional: instant 1-click access for your own machines (persists tc... address)
tailassist-agent tailcat approval      # Switch back to Approval Required (immediately closes unattended rooms)
tailassist-agent tailcat rotate        # Rotate WireGuard + 256-bit PSK address and revoke prior peers

# On the remote viewer (or just paste tc... into TailConnect Desktop's main Join box — no CLI needed!)
tailassist-agent connect tc<share-address> --open
```

- **Custom DERP relays:** Pass `--derp-map <https-url-or-json-file>` (or `TAILASSIST_TAILCAT_DERP_MAP`) to bootstrap through your own `derper` instead of the default public `tailcat.dev` DERP map.
- **Startup flags:** Launch either daemon with `--tailcat` (or `TAILASSIST_TAILCAT=1`), plus optional `--tailcat-unattended` (`TAILASSIST_TAILCAT_UNATTENDED=1`).
- **Note:** Because regular web browsers cannot dial WireGuard UDP natively, Tailcat mode is for **TailConnect-to-TailConnect** (Desktop UI or `tailassist-agent connect`) — use **Guest Browser Funnel** or **Direct Network** for zero-install browser guests.

## Privacy-First Telemetry & Proof-of-Work Stats

TailConnect includes an auditable, zero-PII telemetry pipeline (`internal/telemetry` + `services/stats-worker`) for verifiable active installs, OS breakdown, and Direct WebRTC P2P percentages:

- **Zero PII:** Never collects or logs IPs, Tailscale logins/emails, tailnet names, hostnames, room tokens, clipboard contents, or filenames.
- **Monthly Rotating Hash:** Derives `SHA256(local_0600_seed + ":" + YYYY-MM)` so there is zero cross-month tracking, locally throttled to at most 1 heartbeat per UTC day.
- **Transparent & Opt-Out:** Disabled by default in `--dev-local`, unconditionally honors `DO_NOT_TRACK=1`, `TAILASSIST_NO_TELEMETRY=1`, and `--no-telemetry`, and exposes a live toggle + exact JSON payload inspector in the **Settings** tab.

See [Telemetry & Public Stats Specification](docs/telemetry.md) for the exact wire schemas, Cloudflare Worker + D1 deployment steps, and Shields.io badge templates.

## Documentation & Governance

- [Optional private Mac server monitoring and owner recovery](docs/private-server-monitor.md)
- [Closed-lid display recovery and operator checks](docs/mac-closed-display.md)
- [Remote unlock on Linux and Windows](docs/linux-windows-remote-unlock.md)
- [Remote unlock: type the Mac password on its lock screen, no Screen Sharing](docs/macos-remote-unlock.md)
- [Unlock your Mac inside TailConnect on Linux with Apple Screen Sharing](docs/mac-remote-unlock.md)
- [Locked-session pointer control and its limits](docs/mac-locked-session.md)
- [Private server and signed Mac validation results](docs/benchmarks/2026-12-13/server-and-mac.md)
- [TailAssist 0.2.4 installed on Linux, macOS and Windows](docs/benchmarks/2026-12-13/installed-024.md)
- [Mac 0.2.5 display and locked-pointer retest](docs/benchmarks/2026-12-13/mac-025.md)
- [Monitor-free closed-lid test and Mac 0.2.6 pointer results](docs/benchmarks/2026-12-13/mac-026.md)
- [Architecture Blueprint](docs/architecture.md)
- [Wire Protocol Specification](docs/protocol.md)
- [Security Threat Model & Audit Summary](docs/security-threat-model.md)
- [Privacy-First Telemetry & Public Stats](docs/telemetry.md)
- [Desktop Packaging & Signing Manifests](apps/desktop/build/README.md)
- [MVP Roadmap & Open-Source Release Checklist](docs/roadmap.md)
- [Security Policy](SECURITY.md) · [Contributing](CONTRIBUTING.md) · [Code of Conduct](CODE_OF_CONDUCT.md) · [Apache-2.0 License](LICENSE)
