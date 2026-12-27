# TailConnect

Monorepo for **TailConnect**, a private, peer-to-peer remote desktop and meeting app. Use it to **reach your own computers**, **help someone with their screen** and **host small video meetings**. It includes **Tailnet, Funnel, Tailcat and Direct Network connections**, **native GPU capture on macOS, Windows and Linux**, **low-latency adaptive streaming**, **files, clipboard and chat over WebRTC**, and **signed self-updates**.

Each host runs a single pure-Go process (`apps/desktop`, or the headless `apps/agent`) that holds the state for its own rooms. The desktop shells, guest browsers and the CLI all connect to that host directly. Rooms, signaling, media routing and file staging stay on that computer and never pass through a TailConnect server.

> **Network baseline:** Rooms are private to your tailnet by default, through embedded Tailscale (`tsnet`). Public Funnel invites, Tailcat codes, Direct Network links and the optional Cloudflare workers start only when the host turns them on.

[Try the browser demo](https://tailconnect.com/#how-it-works) · [Read the guide](https://tailconnect.com/docs) · [Architecture](#architecture--logic-flows) · [Tech stack](#tech-stack) · [Run from source](#running-from-source) · [Contribute](CONTRIBUTING.md)

**Early preview.** Download installers for macOS, Windows and Linux from [GitHub Releases](https://github.com/itsarvinddev/tailconnect/releases). The demo uses sample computers and files and cannot connect to a real device. For package choices and permissions, follow the [installation guide](https://tailconnect.com/docs/getting-started/installation). You can join a browser meeting directly from a host's invitation.

---

## Recent Implemented Updates

- **Low-Latency Streaming Pipeline:** A send-side bandwidth estimator of our own reads `transport-cc` feedback, because Pion's GCC stops updating above ~2 Mbit/s on full links. It continuously steers the native encoders below path capacity. Fast WAN links keep the higher presets instead of being capped by round-trip time. Chromium viewers render shared screens with a zero playout buffer (`playout-delay` 0/0). Keyframes come on demand, with a 20 s safety interval.
- **Per-Stage Latency Telemetry:** **More → Stream stats** (or **H**) shows **Typical** and **Slowest 5%** times for Capture and encode, Host send, Network, Viewer buffer, Decode, Wait for display and Total. It joins host RTP timestamps with viewer frame callbacks, using NTP-style clock sync.
- **Native Linux Capture Helper:** `tailconnect-linux-capture` (C11) reads the ScreenCast PipeWire stream as DMA-BUF and encodes H.264/HEVC on the GPU through VA-API, with no CPU copy. On an RX 6650 XT at 3440×1440 it uses about 1% of a core (about 50% before), with 5–6 ms from capture to encoded frame. It falls back to GStreamer, FFmpeg or X11 automatically.
- **Windows & macOS Capture Upgrades:** Windows encodes process-excluded WASAPI audio to Opus inside `tailconnect-win-capture.exe`, using statically linked `libopus 1.5.2`, so no FFmpeg is required. macOS keeps at most two frames inside VideoToolbox and holds only the newest waiting frame, so encoder queues cannot run away on Retina and 4K displays.
- **Relay & Congestion Fixes:** The screen relay and the meeting relay now forward each video packet once. Duplicate bandwidth probes no longer read as 20% loss. Packets reported missing get a 300 ms grace period before they count as lost. The estimate drops only when sending outpaces delivery.
- **Fast Preset & Safe Media Toggles:** A **Fast** preset (1440p/60, 12 Mbps) is the lowest-delay choice on 4K and Retina displays. Quality changes are serialized, so none is dropped. Camera and microphone toggles wait for the first negotiation to settle.
- **Signed Releases & TailConnect File Names:** Release metadata, `update-manifest.json` and downloads are verified against Yuktiv's OpenPGP key. Release files now start with `tailconnect_`; the updater matches files by platform suffix, so installed apps keep updating.

---

## Architecture & Logic Flows

### System Architecture

```mermaid
flowchart TB
    subgraph Clients["Clients"]
        Shell["Desktop shells<br/>macOS AppKit + WKWebView · Windows WebView2 · Linux Chromium app window"]
        Guest["Guest browser<br/>React 19 meeting client"]
        CLI["tailconnect-agent CLI<br/>(slim_agent)"]
    end

    subgraph Reach["Reachability (tailnet by default, others opt-in)"]
        Loop["Loopback dashboard<br/>127.0.0.1:7443"]
        Tsnet["Embedded Tailscale tsnet<br/>:443 / :80"]
        Funnel["Funnel guest listener<br/>:8443 · TURN :10000"]
        Direct["Direct Network<br/>LAN / VPN HTTPS :7444"]
        Tailcat["Tailcat P2P<br/>desktop to desktop"]
    end

    subgraph Host["Go Host — apps/desktop · apps/agent (CGO_ENABLED=0)"]
        HTTP["HTTP API + WebSocket<br/>/api/rooms/{id}/ws · SignalEnvelope"]
        Sig["internal/signaling<br/>Rooms · admission · SDP/ICE relay · bitrate steering"]
        RTC["internal/rtc<br/>Pion peers · Mini-SFU · transport-cc BWE · playout-delay · latency ring"]
        Cap["internal/capture<br/>Native helper bridges · GStreamer / FFmpeg / X11 fallbacks"]
        Plat["Platform services<br/>input · clipboard · files · display · remote unlock · updater"]
        DB[("Local SQLite<br/>peers · trust · audit · settings")]
    end

    subgraph Native["Native capture helpers"]
        Mac["macOS Swift<br/>ScreenCaptureKit → VideoToolbox + AudioToolbox"]
        Win["tailconnect-win-capture.exe<br/>DXGI → Media Foundation + WASAPI / libopus"]
        Lin["tailconnect-linux-capture<br/>PipeWire DMA-BUF → VA-API"]
    end

    subgraph Optional["Optional hosted services"]
        SW["signal-worker<br/>/api/b2b/* · Cloudflare Durable Objects (RAM only)"]
        Stats["stats-worker<br/>Cloudflare D1 usage stats"]
        Rel["GitHub Releases<br/>signed update-manifest.json"]
    end

    Shell --> Loop
    CLI --> Loop
    Guest --> Tsnet & Funnel & Direct
    Shell --> Tailcat
    Loop & Tsnet & Funnel & Direct & Tailcat --> HTTP
    HTTP --> Sig --> RTC
    RTC --> Cap
    Cap --> Mac & Win & Lin
    Sig --> Plat
    Sig --> DB
    Plat --> DB
    Plat -. "update check" .-> Rel
    Plat -. "anonymous usage (opt-out)" .-> Stats
    Guest -. "browser-to-browser signaling (optional)" .-> SW
```

### Session & Admission Flow

Every join, whether a tailnet device, a Funnel guest, a Tailcat peer or a Direct Network visitor, goes through the same host-side admission before it reaches media or input:

```mermaid
flowchart LR
    Room["Host creates room<br/>128-bit invite token · optional 6-digit PIN · 4 h lifetime"] --> Join["Peer opens invitation"]
    Join --> Policy["Admission policy<br/>Tailscale WhoIs · saved trust ·<br/>host approval + PIN · Direct Network passphrase"]
    Policy --> WS["WebSocket upgrade<br/>/api/rooms/{id}/ws"]
    WS --> Neg["SDP offer / answer + ICE<br/>GET /api/ice (STUN · Funnel TURN)"]
    Neg --> PC["Pion PeerConnection"]
    PC --> Media["RTP video / audio"]
    PC --> DC["6 SCTP DataChannels"]
    Policy -. "admitted for viewing" .-> View["View only"]
    View -. "host grants control" .-> Ctrl["Input enabled<br/>(PermissionGuard)"]
    Ctrl -. "revoke or panic" .-> Cut["release_all · grants cleared"]
```

- **Separate permissions:** Viewing and control are granted separately. A host panic action immediately revokes all remote grants and releases held keys and buttons.
- **Scoped listeners:** The Funnel listener serves only `Server.GuestHandler()` routes. Public guests always need host approval, and the host can also require a PIN.
- **Room teardown:** Closing a room tears down its peer connections and clears in-memory chat and clipboard history. Saved files and SQLite audit records follow their own retention rules.

### Low-Latency Media Pipeline

```mermaid
flowchart LR
    Cap["Capture<br/>ScreenCaptureKit · DXGI · PipeWire"] --> Enc["GPU encode<br/>VideoToolbox · Media Foundation · VA-API<br/>keyframes on demand · 20 s safety IDR"]
    Enc -- "Annex-B frames + encode timing<br/>(TAWF over stdout / Unix socket)" --> Host["Go host<br/>RTP packetizer · transport-cc sequence"]
    Host --> SFU["Mini-SFU<br/>deduplicated relayed RTP"]
    Host --> Viewer["Viewer browser<br/>playout-delay 0/0 on Chromium"]
    SFU --> Viewer
    Viewer -- "transport-cc feedback" --> BWE["Send-side BWE<br/>internal/rtc/bwe.go"]
    BWE --> Steer["Bitrate steering<br/>bitrate_steer.go · adaptive ladder"]
    Steer -- "tune: bitrate · fps · resolution" --> Enc
    Steer -- "REMB" --> Pub["Meeting publishers"]
    Viewer -. "latency_request (control channel)" .-> Ring["Per-viewer latency ring<br/>internal/rtc/latency.go"]
```

Key latency invariants:

- **No false congestion:** The estimate drops only while the host sends faster than the path delivers, or when standing queue delay exceeds 100 ms. A busy viewer, a retrying radio or a stalled browser catching up does not cap a light stream.
- **Bounded encoder queues:** macOS holds at most two frames in VideoToolbox (`EncodeGate`). The VA-API helper applies the latest requested bitrate by reopening the encoder, at most once every 2 s.
- **Honest loss accounting:** Relays drop video packets whose sequence number they already forwarded. Missing packets count as lost only if no report lists them within 300 ms.
- **Graceful fallback:** When a native helper is missing or fails, capture falls back to GStreamer, FFmpeg or X11 without user action.

### Connection Options

| Connection                 | Best for                                  | Tailscale account    | Listener                    | Admission                          | Guide                                                                             |
| -------------------------- | ----------------------------------------- | -------------------- | --------------------------- | ---------------------------------- | --------------------------------------------------------------------------------- |
| **Your devices** (tailnet) | Reaching your own computers               | Same account on both | Embedded `tsnet`            | Tailscale identity and saved trust | [First connection](https://tailconnect.com/docs/getting-started/first-connection) |
| **Tailnet only** invite    | Meeting people on a private network       | Tailnet member       | Embedded `tsnet`            | `WhoIs` identity, host approval    | [Tailnet meetings](https://tailconnect.com/docs/connections/tailnet)              |
| **Public invite** (Funnel) | Guests who only have a browser            | Guest: none          | Guest-scoped `:8443`        | Host approval, optional PIN        | [Guest access](https://tailconnect.com/docs/connections/guest-access)             |
| **Tailcat**                | Desktop-to-desktop help without Tailscale | None                 | Tailcat P2P                 | **Ask every time**, shared code    | [Tailcat](https://tailconnect.com/docs/connections/tailcat)                       |
| **Direct Network**         | Existing trusted LAN or VPN               | None                 | Opt-in HTTPS link (`:7444`) | Link passphrase                    | [Direct Network](https://tailconnect.com/docs/connections/direct-network)         |
| **Local development**      | Running from source                       | None                 | `127.0.0.1:7443`            | Loopback only                      | [Local development](https://tailconnect.com/docs/developers/local-development)    |

Check [which network to use](https://tailconnect.com/docs/connections/choosing-a-network) before sending a link. A personal device link and a meeting invitation can give the recipient very different access.

### Native Capture Helpers

| Platform            | Capture                                     | Video encode                                                 | System audio                               | Fallback                                    |
| ------------------- | ------------------------------------------- | ------------------------------------------------------------ | ------------------------------------------ | ------------------------------------------- |
| **macOS 13+**       | ScreenCaptureKit (in-process Swift helper)  | VideoToolbox H.264/HEVC, two-frame `EncodeGate`              | AudioToolbox Opus                          | —                                           |
| **Windows AMD64**   | DXGI Desktop Duplication, GDI fallback      | Media Foundation H.264/HEVC, optional 10-bit P010 HDR        | WASAPI process loopback → static `libopus` | FFmpeg                                      |
| **Windows ARM64**   | FFmpeg `ddagrab` (`gdigrab` fallback)       | FFmpeg hardware encoders (NVENC, QSV, AMF, Media Foundation) | FFmpeg pipeline                            | No native helper yet; FFmpeg is not bundled |
| **Linux (Wayland)** | PipeWire ScreenCast, DMA-BUF (SHM fallback) | VA-API H.264/HEVC via `tailconnect-linux-capture`            | PipeWire / PulseAudio                      | GStreamer, FFmpeg, X11                      |

The Windows and Linux helpers use the 16-byte `TAWF` frame protocol on stdout and take JSON control on stdin (`keyframe`, `tune`, `stop`).

### Session Channels

| DataChannel | Carries                                                                                          |
| ----------- | ------------------------------------------------------------------------------------------------ |
| `control`   | Permissions, panic cut, quality hints and latency probes (reliable)                              |
| `input`     | Normalized `[0.0, 1.0]` pointer coordinates and USB HID scancodes, gated by `PermissionGuard`    |
| `clipboard` | Clipboard sync with SHA-256 `LoopGuard`, a byte cap and sensitive-entry skip                     |
| `chat`      | Reliable room chat                                                                               |
| `files`     | Transfer offers, approvals and SHA-256 metadata                                                  |
| `filedata`  | Payload chunks, alongside resumable HTTP chunk / `Range` transfers with upfront size reservation |

### Session Features

| Feature             | What it does                                                                                                                                                                                                                                                    | Guide                                                                            |
| ------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------- |
| **Meetings**        | Calls open in their own movable, resizable window on supported desktops. Voice input supports local WebAssembly noise suppression (RNNoise, GTCRN and lazy-loaded DeepFilterNet3).                                                                              | [Meeting controls](https://tailconnect.com/docs/sessions/meetings)               |
| **Screen sharing**  | Keeps the presenter's camera in a floating window. Shared system audio starts on where supported.                                                                                                                                                               | [Sharing a screen](https://tailconnect.com/docs/sessions/screen-sharing)         |
| **Remote control**  | Admit a guest for viewing, then grant or revoke control separately. In full screen, move to the top or bottom edge or tap the picture to reveal controls.                                                                                                       | [Control and permissions](https://tailconnect.com/docs/sessions/remote-control)  |
| **Quality presets** | **Auto** by default. Manual ceilings: **Ultra** (4K/120, 28 Mbps), **Crisp** (4K/60, 20 Mbps), **Fast** (1440p/60, 12 Mbps), **Balanced** (1080p/30, 6 Mbps), **Data saver** (4K/30, 3 Mbps), **Low** (720p/15, 1.5 Mbps), **Text clarity** (720p/5, 0.6 Mbps). | [Quality guide](https://tailconnect.com/docs/sessions/quality)                   |
| **Diagnostics**     | **Stream stats** compares sender targets, viewer delivery, path type and latency by stage. **Copy diagnostics for AI** produces a redacted report you can review before sharing.                                                                                | [Stream diagnostics](https://tailconnect.com/docs/sessions/diagnostics)          |
| **Files**           | Choose where to save in the browser. Transfers use WebRTC data channels or resumable HTTP chunks with SHA-256 verification.                                                                                                                                     | [Files and clipboard](https://tailconnect.com/docs/sessions/files-and-clipboard) |

---

## Tech Stack

| Layer                              | Technologies                                                                                                                                                                                                                                                                                                                                                |
| ---------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **Monorepo & Tooling**             | Bun workspaces and test runner, Node.js 24, GNU Make, Biome 2, `go vet` and `go test -race`, headless Chrome CDP budget gate (`scripts/bench-frontend-cdp.mjs`), live WebRTC E2E runner (`scripts/e2e-live-session.mjs`)                                                                                                                                    |
| **Core Go Host & Networking**      | Go (`1.27.4`, `CGO_ENABLED=0`), embedded Tailscale (`tailscale.com` `1.106` / `tsnet`), Tailcat (`0.8`), Pion WebRTC (`webrtc/v4` `4.2`, `interceptor`, `rtp`, `rtcp`, `turn/v5`), `coder/websocket` (`1.8`), pure-Go SQLite (`modernc.org/sqlite` `1.64`), OpenPGP (`ProtonMail/go-crypto`), Ed25519 (`filippo.io/edwards25519`), D-Bus (`godbus/dbus/v5`) |
| **macOS Native Shell & Capture**   | Swift (`AppKit`, `WKWebView`, `ScreenCaptureKit`, `VideoToolbox`, `AudioToolbox`, `CoreGraphics`), Objective-C virtual display and remote unlock helpers, separate `arm64` and `x86_64` builds, macOS 13+                                                                                                                                                   |
| **Windows Native Shell & Capture** | Go + `wailsapp/go-webview2` (`1.0`), C++17 helper (DXGI, D3D11, Media Foundation, WASAPI, static `libopus 1.5.2`), optional LocalSystem service (`apps/windows-service`), NSIS and PowerShell installers                                                                                                                                                    |
| **Linux Native Capture & Shell**   | C11 helper (`libpipewire-0.3`, `libva`, `libavcodec`, `libavfilter`, `libavutil`), GStreamer / FFmpeg / X11 fallbacks, `/dev/uinput` HID rules, Chromium app window, `.deb` with a `systemd --user` unit                                                                                                                                                    |
| **Dashboard & Meeting Client**     | React (`19`), TypeScript (`5.9`), Vite (`6`), Tailwind CSS (`4`), `lucide-react`, `@noble/hashes`, Web Audio `AudioWorklet` + WASM denoising (`@sapphi-red/web-noise-suppressor`, lazy DeepFilterNet3), embedded noVNC (`1.7`), 9 lazy-loaded locales (`en`, `de`, `es`, `fr`, `ja`, `ko`, `pt`, `zh-Hans`, `zh-Hant`)                                      |
| **Shared Wire Protocol**           | Mirrored Go (`internal/protocol`) and TypeScript (`packages/protocol`) schemas for HTTP APIs, WebSocket `SignalEnvelope`, DataChannels, adaptive quality and per-stage latency                                                                                                                                                                              |
| **Site & Documentation**           | Prerendered Vite + React site (`apps/site`), Next.js (`16.5`) + Fumadocs (`16.20`) static MDX docs (`apps/docs`) with search index, OG images, CSP script hashes and `/llms.txt` Markdown exports, Nginx config                                                                                                                                             |
| **Optional Hosted Workers**        | Cloudflare Workers + Wrangler: RAM-only Durable Objects signaling (`services/signal-worker`) and D1 usage stats with an hourly GitHub cron (`services/stats-worker`). Desktop meetings run without either.                                                                                                                                                  |
| **Release & Updates**              | GitHub Actions release matrix, Apple notarization, Windows Authenticode, OpenPGP-signed `SHA256SUMS.txt` and `update-manifest.json`, transactional self-updater (`apps/updater-helper`), Homebrew cask                                                                                                                                                      |

---

## Monorepo Layout

| Path                     | What it is                                                                                                                                                                                 |
| ------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `apps/desktop`           | Desktop host and native shell launcher (macOS, Windows, Linux), embedding the dashboard                                                                                                    |
| `apps/agent`             | Headless host and `tailconnect-agent` CLI (dev port `7443`)                                                                                                                                |
| `apps/desktop/build`     | Native shells and capture helpers: [darwin](apps/desktop/build/darwin), [windows](apps/desktop/build/windows), [linux](apps/desktop/build/linux), icons and manifests                      |
| `apps/web`               | React dashboard and meeting client, embedded into the Go binary via `embedui` (dev port `5173`)                                                                                            |
| `apps/site`              | Product website and interactive demo (dev port `5174`)                                                                                                                                     |
| `apps/docs`              | Fumadocs guides, search and Markdown exports (dev port `3001`)                                                                                                                             |
| `apps/updater-helper`    | Transactional self-update helper                                                                                                                                                           |
| `apps/windows-service`   | Optional Windows service for lock screen and UAC desktop access                                                                                                                            |
| `apps/release-sign`      | Release checksum, manifest signing and verification tool                                                                                                                                   |
| `internal/*`             | Host packages: `signaling`, `rtc`, `capture`, `tailnet`, `directnet`, `tailcatp2p`, `input`, `clipboard`, `files`, `storage`, `display`, `remoteunlock`, `updater`, `releasesign` and more |
| `packages/protocol`      | TypeScript mirror of the Go wire protocol                                                                                                                                                  |
| `services/signal-worker` | Optional Cloudflare signaling worker (AGPL-3.0-only)                                                                                                                                       |
| `services/stats-worker`  | Optional Cloudflare usage statistics worker (AGPL-3.0-only)                                                                                                                                |
| `packaging/homebrew`     | Homebrew cask template                                                                                                                                                                     |
| `scripts`                | Packaging, signing, benchmark, E2E and check scripts                                                                                                                                       |
| `docs`                   | Engineering notes, protocol reference, threat model, roadmap and benchmark reports                                                                                                         |

### A note on the TailAssist name

TailConnect was previously called **TailAssist**. Existing profiles keep their settings. Code, commands, packages and settings use the new name.

Renamed:

- Release files start with `tailconnect_`.
- The Debian, RPM and pacman packages are named `tailconnect` and replace an installed `tailassist` package. They and the AppImage install `tailconnect-desktop`, `tailconnect-agent` and the other programs under the new name.
- The settings folder and its database are named `tailconnect`. A `tailassist` folder or database is renamed on the first normal start.
- Settings are read from `TAILCONNECT_*` variables. The `TAILASSIST_*` spelling still works.
- Every device joins its tailnet as `tailconnect`. A device that joined as `tailassist` is renamed on its next start, which changes its tailnet address.
- Source files, identifiers, workspace packages and the programs built into `bin/` use the new name.
- The updater accepts both program names, and moves an install to the new names once an update contains them.

Still using the original spelling, on purpose:

- The program files inside the Windows, macOS and portable Linux downloads (`tailassist-desktop`, `tailassist-agent` and the rest), and the Windows install folder and service. Copies installed before 0.2.22 only accept an update that contains those names. They change in the release after 0.2.22. `internal/appname` finds a program under either name.
- The macOS bundle ID `dev.itsarvind.tailassist`. macOS ties the Screen Recording and Accessibility permissions to it.
- Names that two different versions, or the app and a server, must agree on: the `X-TailAssist-*` transfer headers, the direct-link cookie, the update folder prefix `.tailassist-update-`, the Windows unlock service and its pipe, the usage statistics event names and the deployed worker names.

`internal/appname` holds both spellings. Use it for any new lookup of a program file, and do not rename anything in the second list without a migration plan.

---

## Getting Started

### Running from source

Use the Go version in [go.mod](go.mod) (currently 1.27.4), Bun, Node.js 24 to match CI, GNU Make and Bash. The examples assume a POSIX shell at the repository root. This local setup does not need a Tailscale account.

```bash
bun install --frozen-lockfile
TAILCONNECT_DATA_DIR="$(mktemp -d)" make dev-agent   # terminal 1: development host
make dev-web                                         # terminal 2: React dashboard
```

- **Dashboard (dev):** <http://127.0.0.1:5173>. Vite proxies the API and WebSocket to `127.0.0.1:7443`, which displays **TailConnect Backend Running**. If an installed copy already owns that port, follow the [alternate port example](https://tailconnect.com/docs/developers/local-development).
- **Embedded build:** `make build`, then `TAILCONNECT_DATA_DIR="$(mktemp -d)" ./bin/tailconnect-agent --dev-local` and open <http://127.0.0.1:7443>.
- **Linux GPU capture helper:** `make linux-capture-helper && ./bin/tailconnect-linux-capture --probe`. This needs a C11 compiler and `libpipewire-0.3-dev`, `libspa-0.2-dev`, `libva-dev`, `libavcodec-dev`, `libavfilter-dev` and `libavutil-dev`.
- **Modes:** The source agent defaults to local mode; the desktop launcher defaults to tailnet mode. See the [configuration reference](https://tailconnect.com/docs/developers/configuration) and [.env.example](.env.example).

### Website and documentation

The [product site](https://tailconnect.com/) and [TailConnect Docs](https://tailconnect.com/docs) share one static distribution. Run `bun run dev:site` (<http://127.0.0.1:5174>) or `bun run dev:docs` (<http://127.0.0.1:3001/docs>). Edit guides in [apps/docs/content/docs](apps/docs/content/docs) and follow [Writing and publishing guides](https://tailconnect.com/docs/developers/documentation).

`bun run build:site` assembles the home page, documentation, search index, social images, sitemap and Markdown into `apps/site/dist/`. Installers are hosted on GitHub Releases, not on the website. Set `TAILCONNECT_DOWNLOAD_VERSION` to a published release tag (for example `v0.2.21`) to show direct download buttons for it, and `TAILCONNECT_SIGNED_CHECKSUMS=true` once that release carries the signed checksum files. Without a version, the site links to the releases page. Download buttons link the tag's GitHub source archive unless `VITE_TAILCONNECT_SOURCE_URL` overrides it. Keep the [server configuration](apps/site/nginx.conf) and generated `.docs-csp.conf` with the tested website. Pushing a commit does not deploy it.

AI assistants can start from the [documentation index](https://tailconnect.com/llms.txt), the [developer bundle](https://tailconnect.com/llms.mdx/docs/developers/llms-full.txt) or the [complete manual](https://tailconnect.com/llms-full.txt). See [Documentation for AI agents](https://tailconnect.com/docs/reference/ai-agents).

### Release packages

| Platform                                   | Package formats                                                   | What to check                                                      |
| ------------------------------------------ | ----------------------------------------------------------------- | ------------------------------------------------------------------ |
| macOS 13 or later, Apple silicon and Intel | Separate DMG and ZIP for each processor, plus app update archives | Screen Recording and Accessibility permissions                     |
| Windows, AMD64 and ARM64                   | Per-user setup EXE or portable ZIP                                | WebView2 availability and capture support                          |
| Linux, AMD64 and ARM64                     | DEB, RPM, pacman package, AppImage or a portable tarball          | Wayland or X11 session, plus VA-API and PipeWire runtime libraries |

Keep portable builds together. The packaged command-line agent (`slim_agent`) hands startup to its sibling desktop executable. Check **Settings → Updates** for the installed version. See [building packages](https://tailconnect.com/docs/developers/packaging) and [desktop manifests](apps/desktop/build/README.md).

---

## Scripts

| Script                                                     | Purpose                                                                                                      |
| ---------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------ |
| `make dev-agent`                                           | Run the development host on `127.0.0.1:7443` (`--dev-local`)                                                 |
| `make dev-web`                                             | Run the dashboard dev server on port `5173`                                                                  |
| `make build`                                               | Build the web bundle, then `tailconnect-agent`, `tailconnect-desktop` and `tailconnect-updater` into `bin/`  |
| `make check`                                               | Full suite ([check.sh](scripts/check.sh)): lint, typecheck, Go `-race`, web/worker/site/docs tests and build |
| `make test` / `make lint`                                  | Go and web tests; `go vet` and Biome                                                                         |
| `make e2e`                                                 | Frontend CDP budget gate plus live WebRTC session E2E                                                        |
| `TAILCONNECT_E2E_REAL_CAPTURE=1 bun run test:e2e`          | Stream a native host's screen as H.264 in live browser E2E and check encoder timing                          |
| `make linux-capture-helper`                                | Build the native PipeWire + VA-API helper next to the binaries                                               |
| `make package-linux` / `package-macos` / `package-windows` | Build release packages into `dist/` (`VERSION=…`)                                                            |
| `bun run dev:site` / `bun run dev:docs`                    | Product site (`5174`) and documentation (`3001`) dev servers                                                 |
| `bun run build:site` / `bun run test:docs`                 | Combined static site build and documentation checks                                                          |
| `bun run lint` / `bun run fmt`                             | Biome check and format                                                                                       |

---

## Release Signing

The [packaging guide](https://tailconnect.com/docs/developers/packaging) covers release builds, Linux package verification and signature checks. The updater requires a detached signature for `update-manifest.json`, including on custom feeds. Sign the final packages after platform signing. Development builds and draft releases are for testing only.

Yuktiv's [OpenPGP release key](internal/releasesign/tailconnect-release.asc) has fingerprint `5A30 74A4 E880 12C1 48CE 9AC4 3608 19D7 9500 ADBC`.

### Code signing policy

Windows packages are not Authenticode signed yet, so SmartScreen may ask you to confirm the first launch. macOS builds are Developer ID signed and notarized. Every release's `SHA256SUMS.txt` and `update-manifest.json` are signed with the OpenPGP release key above. The full [code signing policy](https://tailconnect.com/docs/reference/code-signing-policy) lists the team roles and the privacy policy.

## Privacy and Storage

- **Usage statistics:** **Settings → People and privacy → Anonymous usage statistics** lets you inspect sample reports or turn reporting off. It defaults to on in tailnet mode and off in local development mode, and the installation hash rotates monthly. `DO_NOT_TRACK=1`, `TAILCONNECT_NO_TELEMETRY=1` or `--no-telemetry` turns it off for the process. [Privacy and usage reports](https://tailconnect.com/docs/reference/privacy). The aggregate numbers are public and live at [tailconnect.com/stats](https://tailconnect.com/stats), served from `https://stats.tailconnect.com/public-stats.json`.
- **File staging:** The host reserves a file's full declared size when an upload starts. The defaults allow 4 GiB per file, 16 GiB across staged payloads and 8,192 records. Idle transfers expire after one hour and completed temporary copies after 24 hours. Files saved to user folders are never cleaned up. [Local storage and retention](https://tailconnect.com/docs/reference/storage)

---

## Conventions

Read [CONTRIBUTING.md](CONTRIBUTING.md) before opening a pull request. It covers checkout setup, which checks to run, engineering requirements and [contribution licenses](CONTRIBUTING.md#contribution-licenses). Design references live in the [application architecture](https://tailconnect.com/docs/developers/architecture), [protocol reference](https://tailconnect.com/docs/developers/protocol) and [privacy and usage reports](https://tailconnect.com/docs/reference/privacy).

- **Wire protocol:** Change `internal/protocol` and `packages/protocol` together, and keep them mirrored.
- **Go host:** Go binaries stay `CGO_ENABLED=0`. Native code belongs in the separate helper executables under `apps/desktop/build`.
- **Legacy names:** Keep the identifiers that [still use the original spelling](#a-note-on-the-tailassist-name) unchanged.

[Security policy](SECURITY.md) · [Contributing](CONTRIBUTING.md) · [Code of conduct](CODE_OF_CONDUCT.md)

## Licensing

Copyright 2026 TailAssist Contributors (now TailConnect).

| Material                                                                                                                    | License                                                                                                                                           |
| --------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------- |
| Desktop apps, embedded host, browser client, shared protocol, site and docs software, and other first-party code by default | [GNU GPL version 3 only](LICENSE) (`GPL-3.0-only`)                                                                                                |
| Standalone [signaling](services/signal-worker) and [statistics](services/stats-worker) workers                              | [GNU AGPL version 3 only](services/LICENSE) (`AGPL-3.0-only`)                                                                                     |
| Original documentation prose and diagrams, including this README, the guides and their Markdown exports                     | [Creative Commons Attribution 4.0 International](https://creativecommons.org/licenses/by/4.0/) (`CC-BY-4.0`, [full text](LICENSES/CC-BY-4.0.txt)) |
| TailConnect name, Pointer T logo and official icons                                                                         | [Trademark and artwork policy](TRADEMARKS.md)                                                                                                     |

The website scenes in `apps/site/public` (`alpine`, `call`, `office` and `twilight`) and the device artwork in `apps/web/src/assets/plates` are original images created by the project maintainer with AI image tools. They are covered by the GPLv3 grant for artwork included in the software.

Code examples follow the license of the component they illustrate. Third-party materials keep their own terms and notices. These include statically linked `libopus` in the Windows capture helper ([BSD-3-Clause](LICENSES/libopus-BSD-3-Clause.txt)) and the embedded noVNC in the macOS remote-unlock viewer. A release's own license files describe that version.
