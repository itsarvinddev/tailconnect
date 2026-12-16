# TailConnect

Reach your own computer, help someone with their screen, or host a small video meeting. TailConnect runs the room, signaling and media service directly on the host computer, combining a pure-Go (`CGO_ENABLED=0`) host, embedded Tailscale (`tsnet`), Pion WebRTC, native GPU capture helpers and a React dashboard.

[Try the browser demo](https://tailconnect.com/#how-it-works) · [Read the guide](https://tailconnect.com/docs) · [Architecture & flow](#architecture-and-logic-flow) · [Tech stack](#tech-stack) · [Set up a development build](#running-from-source) · [Contribute](CONTRIBUTING.md)

**Private preview.** Public installers are not available yet. The demo uses sample computers and files and cannot connect to a real device. If you have a preview package, follow the [installation guide](https://tailconnect.com/docs/getting-started/installation). You can join a browser meeting directly from a host's invitation.

TailConnect was previously called **TailAssist**. Existing profiles retain their settings and device identities. The `tailassist-agent` command, `TAILASSIST_*` variables, package names and some update artifacts keep their original spelling for compatibility.

## Choosing a connection

| What you want to do                                       | Where to start                                                                                                                                                                      |
| --------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Connect two of your computers                             | Sign in to the same Tailscale account on both devices. Choose a computer and select **Connect**. [First connection](https://tailconnect.com/docs/getting-started/first-connection)  |
| Meet people on a private network                          | Create a **Tailnet only** invitation. [Tailnet meetings](https://tailconnect.com/docs/connections/tailnet)                                                                          |
| Invite someone who only has a browser                     | Use a **Public invite** when Tailscale Funnel is available. The guest opens the link and waits for admission. [Guest access](https://tailconnect.com/docs/connections/guest-access) |
| Get help between desktop apps without a Tailscale account | Choose **Ask every time** and share a Tailcat code privately. [Tailcat](https://tailconnect.com/docs/connections/tailcat)                                                           |
| Reach a host over an existing trusted LAN or VPN          | Review the access granted by an opt-in [Direct Network link](https://tailconnect.com/docs/connections/direct-network).                                                              |

Check [which network to use](https://tailconnect.com/docs/connections/choosing-a-network) before sending a link. A personal device link and a meeting invitation can give the recipient very different access.

## During a session

- **Meetings.** On supported desktops the call opens in its own movable, resizable window. Check microphone, camera and sharing status on the dashboard and choose **Return to call** to bring the window forward. Camera and microphone toggles wait for initial WebRTC negotiation to settle rather than failing early, and voice input supports local WebAssembly AI noise suppression (RNNoise, GTCRN and lazy-loaded DeepFilterNet3). [Meeting controls](https://tailconnect.com/docs/sessions/meetings)
- **Screen sharing.** Keep the presenter's camera visible in a floating window, drag it out of the way or hide it. Shared system audio starts on where supported — captured and encoded to Opus directly inside the native macOS and Windows helpers (no FFmpeg required on Windows) and via PipeWire/PulseAudio on Linux. Use the playback prompt if the browser blocks autoplay. [Sharing a screen](https://tailconnect.com/docs/sessions/screen-sharing)
- **Remote control.** Admit a meeting guest for viewing, then grant or revoke control separately. A host panic action immediately revokes all remote grants and releases held keys and buttons. In full screen, move to the top or bottom edge or tap the picture to reveal controls. [Control and permissions](https://tailconnect.com/docs/sessions/remote-control)
- **Quality and low latency.** Start with **Auto**. Manual presets set a ceiling: **Ultra** (4K/120, 28 Mbps), **Crisp** (4K/60, 20 Mbps), **Fast** (1440p/60, 12 Mbps — tuned for the lowest delay on 4K/Retina displays), **Balanced** (1080p/30, 6 Mbps), **Data saver** (4K/30, 3 Mbps), **Low** (720p/15, 1.5 Mbps) and **Text clarity** (720p/5, 0.6 Mbps). Quality changes are serialized so rapid switches are never dropped. With native capture, send-side `transport-cc` bandwidth estimation steers encoder bitrate below path capacity without capping fast WAN links solely by RTT, and Chromium viewers render shared screens with zero playout buffer. [Quality guide](https://tailconnect.com/docs/sessions/quality)
- **Stream stats and per-stage latency.** Open **More → Stream stats** (or press **H**) while the picture is moving to compare sender targets, viewer delivery, path type and **Latency by stage** (**Typical** and **Slowest 5%** across Capture and encode, Host send, Network, Viewer buffer, Decode, Wait for display and Total). For a problem during a call, both participants can choose **Copy diagnostics for AI** and review the redacted report before sending it anywhere. [Stream diagnostics](https://tailconnect.com/docs/sessions/diagnostics) · [Troubleshooting](https://tailconnect.com/docs/reference/troubleshooting)
- **Files.** A browser file picker lets you choose where to save. Transfers use WebRTC data channels or resumable HTTP chunks with SHA-256 verification. If the browser download manager handles the file, use that manager to check progress or cancel. [Files and clipboard](https://tailconnect.com/docs/sessions/files-and-clipboard)

## Architecture and logic flow

TailConnect has no required central media server: the host computer owns its room state, signaling, media routing and temporary file staging.

```text
Desktop shell (AppKit/WebView2/Chromium) or Guest browser
  │  React 19 SPA (apps/web, embedded in Go binary via embedui)
  │
  ├── HTTP + WebSocket (/api/rooms/{id}/ws, SignalEnvelope) ──────────────┐
  │     ▲ Tailscale tsnet (:443/:80) · Funnel GuestHandler (:8443)        │
  │     │ Direct Network LAN/VPN · Tailcat P2P · Local loopback (:7443)   │
  │                                                                       ▼
  └── WebRTC (Pion v4: RTP video/audio + 6 SCTP DataChannels) ──► Go Host (apps/desktop | apps/agent)
                                                                    ├── internal/signaling
                                                                    │     Room lifecycle, policy/admission,
                                                                    │     SDP/ICE relay, bitrate steering
                                                                    ├── internal/rtc
                                                                    │     Pion peers, Mini-SFU (deduped RTP),
                                                                    │     transport-cc BWE, adaptive ladder,
                                                                    │     playout-delay (0/0), latency ring
                                                                    ├── internal/capture + native helpers
                                                                    │     macOS: ScreenCaptureKit → VideoToolbox (2-frame gate) + AudioToolbox
                                                                    │     Windows: DXGI/GDI → Media Foundation + WASAPI/libopus (TAWF)
                                                                    │     Linux: PipeWire DMA-BUF → VA-API C11 helper (TAWF) / GStreamer
                                                                    └── Host platform & state
                                                                          input (PermissionGuard), clipboard (LoopGuard),
                                                                          files (SHA-256 staging), SQLite audit/peers
```

### End-to-end runtime flow

1. **Startup and network reachability.**
   `apps/desktop` (or headless `apps/agent`) initializes local SQLite state (`TAILASSIST_DATA_DIR`), starts the loopback dashboard (`127.0.0.1:7443`) and brings up the selected transport: embedded `tsnet` on a Tailscale tailnet (default for desktop), an opt-in guest-only Funnel listener on port `8443` scoped strictly to `Server.GuestHandler()`, opt-in Direct Network HTTPS links over LAN/VPN, Tailcat P2P between desktop apps, or `--dev-local` without Tailscale. Desktop session windows open via a short-lived, single-use launch ticket from the local host.
2. **Room creation, admission and signaling.**
   The host creates an in-memory room with a 128-bit invite token, optional 6-digit PIN and a 4-hour default lifetime. Joining peers pass policy checks (Tailscale `WhoIs` identity, saved trust, explicit host approval + optional PIN, or Direct Network passphrase) before upgrading to `/api/rooms/{id}/ws`. Over the WebSocket, `SignalEnvelope` messages coordinate membership, separate viewing/control permissions, SDP offers/answers and ICE candidates from `GET /api/ice` (including an optional embedded Funnel TURN listener on port `10000`). Camera and microphone toggles wait until the first offer/answer settles.
3. **Native capture, adaptive quality and low-latency media.**
   - **Capture & hardware encode.** On macOS, the in-process Swift helper captures via ScreenCaptureKit, encodes H.264/HEVC in VideoToolbox behind a two-frame `EncodeGate` (holding only the newest waiting frame so encoder queues never run away on Retina/4K displays) and encodes system audio via AudioToolbox Opus over a Unix socket. On Windows, `tailassist-win-capture.exe` captures via DXGI Desktop Duplication (with GDI fallback), encodes H.264/HEVC (including optional 10-bit P010 HDR) via Media Foundation, and encodes process-excluded WASAPI loopback audio directly with statically linked `libopus`. On Linux Wayland, `tailassist-linux-capture` reads the ScreenCast PipeWire stream via DMA-BUF (zero CPU copy, shared-memory fallback) and encodes H.264/HEVC on the GPU via VA-API, falling back automatically to GStreamer, FFmpeg or X11 when unavailable. Both Windows and Linux helpers stream Annex-B frames with capture-to-encode timing over the 16-byte `TAWF` stdout protocol and accept live JSON control commands on stdin (on-demand keyframes, 20 s safety IDR interval, live bitrate/fps/resolution retuning).
   - **Routing, congestion control and zero playout delay.** `internal/rtc` stamps outgoing RTP packets with `transport-cc` sequence numbers, forwards meeting tracks through the non-transcoding Mini-SFU (default 6 meeting peers; dedicated member screen publishers do not consume a peer slot), and deduplicates relayed video RTP sequence numbers (`internal/rtc/rtp_dedupe.go`) so browser bandwidth-probe retransmissions do not trigger SRTP replay drops. A custom send-side bandwidth estimator (`internal/rtc/bwe.go`) consumes `transport-cc` feedback with a 300 ms out-of-order loss grace window and cuts the estimate only when sending outpaces delivery (or standing queue delay exceeds 100 ms). `internal/signaling/bitrate_steer.go` continuously steers live-tunable native encoders below that ceiling, coordinates ladder transitions in `internal/rtc/adaptive.go`, and relays limits as REMB to meeting publishers. For Chromium viewers, `internal/rtc/playout.go` attaches the `playout-delay` RTP extension (`min=0, max=0`) to shared screen tracks so decoded frames display immediately without a jitter buffer.
   - **Per-stage latency telemetry.** When a viewer opens **Stream stats**, the host enables an on-demand per-viewer RTP timestamp ring (`internal/rtc/latency.go`) and answers `latency_request` probes over the `control` channel. The browser joins host encode/send timestamps with local receive/decode/display callbacks by RTP timestamp using NTP-style clock sync.
4. **Control, input, clipboard and file channels.**
   Each peer connection opens six labeled SCTP DataChannels: `control` (reliable permissions, panic cut, quality hints, latency probes), `input` (normalized `[0.0, 1.0]` pointer coordinates and USB HID scancodes gated by `internal/input` `PermissionGuard`, flushed with `release_all` on revoke or panic), `clipboard` (SHA-256 `LoopGuard`, configurable byte cap and sensitive-entry skip), `chat` (reliable room chat), `files` (transfer offers, approvals and SHA-256 metadata) and `filedata` (payload chunks alongside resumable HTTP chunk/Range transfers with upfront size reservation). Closing a room tears down peer connections and clears in-memory chat and clipboard history while leaving saved files and local SQLite audit records on their own lifecycles.

Read the [application architecture guide](https://tailconnect.com/docs/developers/architecture), [engineering architecture](docs/architecture.md) and [wire protocol reference](docs/protocol.md) for package-level details.

## Tech stack

| Layer                              | Technologies                                                                                                                                                                                                                                                                                                                                               |
| ---------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **Core Go host & networking**      | Go 1.27.4 (`CGO_ENABLED=0` binaries), embedded Tailscale (`tailscale.com` / `tsnet`), Tailcat P2P (`tailscale/tailcat`), Pion WebRTC v4 (`webrtc/v4`, `interceptor`, `rtp`, `rtcp`, `turn/v5`), `coder/websocket`, pure-Go SQLite (`modernc.org/sqlite`), OpenPGP (`ProtonMail/go-crypto`) & Ed25519 (`filippo.io/edwards25519`), D-Bus (`godbus/dbus/v5`) |
| **macOS native shell & capture**   | Swift (`AppKit`, `WKWebView`, `ScreenCaptureKit`, `VideoToolbox`, `AudioToolbox`, `CoreGraphics`) and Objective-C (`TailAssistDisplay.m`, `TailAssistUnlock.m`), Universal 2 (`arm64` + `x86_64`) targeting macOS 13+                                                                                                                                      |
| **Windows native shell & capture** | Go + `wailsapp/go-webview2` (WebView2), C++17 native helper (`TailAssistWinCapture.cpp`: DXGI Desktop Duplication, D3D11, Media Foundation H.264/HEVC + 10-bit P010 HDR, GDI fallback, WASAPI process loopback, statically linked `libopus 1.5.2`), optional Windows Service (`apps/windows-service`), NSIS & PowerShell installers                        |
| **Linux native capture & shell**   | C11 native helper (`TailAssistLinuxCapture.c`: `libpipewire-0.3` DMA-BUF/SHM + `libva` / `libavcodec` / `libavfilter` / `libavutil` VA-API H.264/HEVC), GStreamer / FFmpeg / X11 fallbacks, `/dev/uinput` HID rules, Chromium app window / browser UI, `.deb` + `systemd --user` unit                                                                      |
| **Dashboard & meeting client**     | React 19, TypeScript 5.9, Vite 6, Tailwind CSS 4, `lucide-react`, `@noble/hashes`, local Web Audio `AudioWorklet` + WASM denoising (RNNoise & GTCRN via `@sapphi-red/web-noise-suppressor`, lazy DeepFilterNet3), embedded `noVNC` 1.7.0 (macOS remote unlock), 9 lazy-loaded locales (`en`, `de`, `es`, `fr`, `ja`, `ko`, `pt`, `zh-Hans`, `zh-Hant`)     |
| **Shared wire protocol**           | Mirrored Go (`internal/protocol`) and TypeScript (`packages/protocol`) schemas for HTTP APIs, WebSocket `SignalEnvelope`, DataChannels, adaptive quality and per-stage latency                                                                                                                                                                             |
| **Product site & documentation**   | Vite 6 + React 19 prerendered site (`apps/site`), Next.js 16 + Fumadocs 16 static MDX docs (`apps/docs`) with search index, OG images, generated CSP script hashes and `/llms.txt` AI Markdown exports, Nginx config                                                                                                                                       |
| **Optional hosted workers**        | Cloudflare Workers + TypeScript (`wrangler`): RAM-only Durable Objects signaling (`services/signal-worker`) and D1 + hourly GitHub cron usage stats (`services/stats-worker`) — desktop meetings run without either                                                                                                                                        |
| **Build, lint & verification**     | Bun workspaces & unit test runner, Node.js 24, GNU Make, Biome 2, `go vet` & `go test -race`, headless Chrome CDP budget gate (`scripts/bench-frontend-cdp.mjs`) and live WebRTC E2E runner (`scripts/e2e-live-session.mjs`)                                                                                                                               |

## Preview packages

| Platform                                   | Package formats                                 | What to check                                                                                                                                              |
| ------------------------------------------ | ----------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------- |
| macOS 13 or later, Apple silicon and Intel | Universal DMG and app update archive            | Screen Recording and Accessibility permissions. Uses AppKit, WKWebView, ScreenCaptureKit, bounded VideoToolbox (max 2 in-flight frames) and AudioToolbox.  |
| Windows, AMD64 and ARM64                   | Per-user setup EXE or portable ZIP              | WebView2 availability and capture support. The AMD64 helper uses DXGI/Media Foundation and statically linked `libopus` for WASAPI audio (FFmpeg fallback). |
| Linux, AMD64 and ARM64                     | DEB for Debian or Ubuntu, or a portable tarball | Wayland or X11 session and VA-API/PipeWire runtime libraries. Uses `tailassist-linux-capture` on Wayland first, falling back to GStreamer, FFmpeg or X11.  |

Keep portable builds together. The packaged command-line agent (`slim_agent`) hands startup to its sibling desktop executable. Check **Settings → Updates** for the installed version. Local, signed and published builds can differ in helper programs, permissions and update availability. See [building packages](https://tailconnect.com/docs/developers/packaging) and [desktop manifests](apps/desktop/build/README.md).

## Running from source

Use the Go version in [go.mod](go.mod) (currently 1.27.4), Bun, Node.js 24 to match CI, GNU Make and Bash. The examples assume a POSIX shell at the repository root. No Tailscale account is needed for this local setup.

In the first terminal, install workspace dependencies and start a development host with its own temporary profile.

```bash
bun install --frozen-lockfile
TAILASSIST_DATA_DIR="$(mktemp -d)" make dev-agent
```

In a second terminal, start the React dashboard.

```bash
make dev-web
```

Open `http://127.0.0.1:5173`. Vite proxies the API and WebSocket to `127.0.0.1:7443`. In this setup the backend root on port 7443 displays **TailConnect Backend Running**. If an installed copy already owns that port, follow the [alternate port example](https://tailconnect.com/docs/developers/local-development).

To run the embedded dashboard, stop the development servers and build the source binaries.

```bash
make build
./bin/tailassist-agent version
TAILASSIST_DATA_DIR="$(mktemp -d)" ./bin/tailassist-agent --dev-local
```

Open `http://127.0.0.1:7443`. The binary now contains the dashboard. Source builds use a development version until packaging supplies a release version. Use a separate persistent data directory for each running host if you want to keep settings between runs.

On Linux, you can also build the optional native PipeWire + VA-API GPU capture helper next to the binaries (requires a C11 compiler and `libpipewire-0.3-dev`, `libspa-0.2-dev`, `libva-dev`, `libavcodec-dev`, `libavfilter-dev` and `libavutil-dev`):

```bash
make linux-capture-helper
./bin/tailassist-linux-capture --probe
```

The source agent defaults to local mode; the desktop launcher defaults to tailnet mode. Run `make check` ([check.sh](scripts/check.sh)) for the full lint, typecheck, Go `-race`, web/worker/site/docs and build suite, or `TAILASSIST_E2E_REAL_CAPTURE=1 bun run test:e2e` to exercise native H.264 capture in live browser E2E. Read the [configuration reference](https://tailconnect.com/docs/developers/configuration), [.env.example](.env.example) and [contributor guide](CONTRIBUTING.md) for mode selection, limits and platform checks.

## Website and documentation

The [product site](https://tailconnect.com/) and [TailConnect Docs](https://tailconnect.com/docs) share one static distribution. After installing workspace dependencies, choose the development server for your task.

| Task                                 | Command            | Local URL                    |
| ------------------------------------ | ------------------ | ---------------------------- |
| Product website and interactive demo | `bun run dev:site` | `http://127.0.0.1:5174`      |
| Fumadocs guides, search and Markdown | `bun run dev:docs` | `http://127.0.0.1:3001/docs` |

Edit public guides in [apps/docs/content/docs](apps/docs/content/docs). Follow [Writing and publishing guides](https://tailconnect.com/docs/developers/documentation) for navigation, illustrations and export checks.

```bash
bun run build:site
bun run test:docs
```

The combined build assembles the Vite home page, Next.js documentation, search index, social images, sitemap and Markdown into `apps/site/dist/`. A docs-only build with `bun run build:docs` writes to `apps/docs/out/`. Keep the [server configuration](apps/site/nginx.conf) and generated `.docs-csp.conf` with the tested website. Pushing a commit does not deploy it.

The development site can discover complete package sets under `dist/<version>/`. A production build only includes installers when `TAILASSIST_DOWNLOAD_VERSION` selects a complete set. It verifies the Yuktiv signature on `SHA256SUMS.txt` and checks all ten artifacts against those hashes. For GPL releases, set `VITE_TAILASSIST_SOURCE_URL` to the HTTPS download for that version's reviewed source. Without a selected version the build shows preview availability or a configured public `VITE_TAILASSIST_URL`.

### Release signing

The [release signing guide](docs/release-signing.md) covers Linux package verification, Apple notarization and Windows Authenticode. The updater requires a detached signature for `update-manifest.json`, including on custom feeds. Sign the final packages after platform signing. Development builds and draft releases are for testing.

Yuktiv’s [OpenPGP release key](internal/releasesign/tailconnect-release.asc) has fingerprint `5A30 74A4 E880 12C1 48CE 9AC4 3608 19D7 9500 ADBC`.

### Markdown for AI assistants

Start with the [documentation index](https://tailconnect.com/llms.txt) to find a page. For example, fetch [stream diagnostics in Markdown](https://tailconnect.com/llms.mdx/docs/sessions/diagnostics.md) for a call-quality question. The [developer bundle](https://tailconnect.com/llms.mdx/docs/developers/llms-full.txt) and [complete manual](https://tailconnect.com/llms-full.txt) support wider context and offline use.

These files come from the same public MDX collection as the website. See [Documentation for AI agents](https://tailconnect.com/docs/reference/ai-agents) for the URL pattern, topic bundles and guidance on sharing diagnostics.

## Privacy and storage

Use **Settings → People and privacy → Anonymous usage statistics** to inspect sample reports or turn them off. Reporting defaults to on in tailnet mode and off in local development mode. An installation hash rotates monthly. `DO_NOT_TRACK=1`, `TAILASSIST_NO_TELEMETRY=1` or `--no-telemetry` disables reporting for the process. [Privacy and usage reports](https://tailconnect.com/docs/reference/privacy)

The host reserves a file's full declared size when upload starts. Defaults allow 4 GiB per file, 16 GiB across staged payloads and 8,192 records. Idle transfers expire after one hour and completed temporary copies after 24 hours. Cleanup leaves files saved to user folders intact. Restarting the host can clear staging. See [local storage and retention](https://tailconnect.com/docs/reference/storage) and [storage recovery measurements](docs/benchmarks/2026-12-13/scaling.md#storage-and-recovery).

## Source map

| Area                                                | Source                                                                                                                                                                                                                            |
| --------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Local host, desktop shell, updater and services     | [agent](apps/agent), [desktop](apps/desktop), [updater helper](apps/updater-helper), [Windows service](apps/windows-service), [release signer](apps/release-sign)                                                                 |
| Native OS shells and GPU/audio capture helpers      | [macOS Swift/ObjC](apps/desktop/build/darwin), [Windows DXGI/WASAPI/Opus](apps/desktop/build/windows), [Linux PipeWire/VA-API](apps/desktop/build/linux)                                                                          |
| Live user interface, product demo and public manual | [web](apps/web), [site](apps/site), [docs](apps/docs)                                                                                                                                                                             |
| Shared wire types                                   | [Go](internal/protocol), [TypeScript](packages/protocol)                                                                                                                                                                          |
| Room lifecycle, media, BWE, latency and capture     | [signaling](internal/signaling), [WebRTC](internal/rtc), [capture](internal/capture)                                                                                                                                              |
| Connection options                                  | [tailnet](internal/tailnet), [Direct Network](internal/directnet), [Tailcat](internal/tailcatp2p)                                                                                                                                 |
| Platform, unlock, signing and storage               | [display](internal/display), [input](internal/input), [clipboard](internal/clipboard), [files](internal/files), [storage](internal/storage), [remote unlock](internal/remoteunlock), [release verification](internal/releasesign) |
| Optional services                                   | [signaling worker](services/signal-worker), [usage statistics worker](services/stats-worker)                                                                                                                                      |

Read the [application architecture](https://tailconnect.com/docs/developers/architecture) and [protocol guide](https://tailconnect.com/docs/developers/protocol). The repository also contains [architecture notes](docs/architecture.md), [wire reference](docs/protocol.md), [threat model](docs/security-threat-model.md), [usage report specification](docs/telemetry.md) and [roadmap](docs/roadmap.md).

## Measurements and validation

Use the build, device pair and test conditions in each report when interpreting results. Earlier reports use the TailAssist name. They document a particular test run and do not establish performance or release readiness for a later package.

- [Feature audit and release checks](docs/feature-audit-2026-12-11.md) · [Hardware measurements](docs/benchmarks/2026-12-11/report.md) · [Critical paths](docs/benchmarks/2026-12-13/report.md)
- [Viewer queues and transfer load](docs/benchmarks/2026-12-13/scaling.md) · [Recovery and browser saves](docs/benchmarks/2026-12-13/recovery.md) · [Video memory and pacing](docs/benchmarks/2026-12-13/memory.md) · [Two-hour soak](docs/benchmarks/2026-12-13/endurance.md)
- [Device retest](docs/benchmarks/2026-12-13/device-retest.md) · [Native capture and audio](docs/benchmarks/2026-12-13/native-capture.md) · [Installed 0.2.4 apps](docs/benchmarks/2026-12-13/installed-024.md) · [Server and Mac validation](docs/benchmarks/2026-12-13/server-and-mac.md)
- Mac retests for [0.2.5](docs/benchmarks/2026-12-13/mac-025.md), [0.2.6](docs/benchmarks/2026-12-13/mac-026.md) and [0.2.9](docs/benchmarks/2026-12-13/mac-029.md)
- Build notes for [0.2.10–0.2.11](docs/benchmarks/2026-12-14/release-0211.md), [0.2.12](docs/benchmarks/2026-12-14/release-0212.md) and [0.2.13](docs/benchmarks/2026-12-14/release-0213.md)

The [repository notes](docs) also cover platform-specific behavior, including [closed-display recovery](docs/mac-closed-display.md), [Mac locked sessions](docs/mac-locked-session.md), [native Mac support](docs/macos-remote-unlock.md), [Apple Screen Sharing compatibility](docs/mac-remote-unlock.md) and [Linux and Windows session limits](docs/linux-windows-remote-unlock.md). [Optional server monitoring](docs/private-server-monitor.md) is separate from the desktop installers.

[Security policy](SECURITY.md) · [Contributing](CONTRIBUTING.md) · [Code of conduct](CODE_OF_CONDUCT.md)

## Licensing

Copyright 2026 TailAssist Contributors (now TailConnect).

| Material                                                                                                                    | License                                                                                                                                           |
| --------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------- |
| Desktop apps, embedded host, browser client, shared protocol, site and docs software, and other first-party code by default | [GNU GPL version 3 only](LICENSE) (`GPL-3.0-only`)                                                                                                |
| Standalone [signaling](services/signal-worker) and [statistics](services/stats-worker) workers                              | [GNU AGPL version 3 only](services/LICENSE) (`AGPL-3.0-only`)                                                                                     |
| Original documentation prose and diagrams, including this README, the guides and their Markdown exports                     | [Creative Commons Attribution 4.0 International](https://creativecommons.org/licenses/by/4.0/) (`CC-BY-4.0`, [full text](LICENSES/CC-BY-4.0.txt)) |
| TailConnect name, Pointer T logo and official icons                                                                         | [Trademark and artwork policy](TRADEMARKS.md)                                                                                                     |

Code examples follow the license of the component they illustrate. Third-party materials retain their own terms and notices, including statically linked `libopus` in the Windows capture helper ([BSD-3-Clause](LICENSES/libopus-BSD-3-Clause.txt)) and embedded `noVNC` in the macOS remote-unlock viewer. A release's own license files describe that version. See [contributing](CONTRIBUTING.md#contribution-licenses) for how these terms apply to new work.
