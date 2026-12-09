# TailAssist

> **Status:** Private repository under active development (planned open-source release at `v1.0`).

**TailAssist** is a serverless, zero-CLI remote desktop and integrated Meet application built on **embedded Tailscale (`tsnet`)** and **WebRTC (`pion/webrtc/v4`)**.

No central relay account, no port forwarding, no terminal commands for end users. Each host runs a single self-contained binary (headless agent or desktop app) that brings its own Tailscale node, peer identity verification (`WhoIs`), WebRTC media engine (1-on-1 or 3–6 person Mini-SFU), and embedded web UI for browser guests.

## Core Capabilities (Target Architecture)

- **Remote Desktop & Audio:** Hardware-accelerated screen capture (ScreenCaptureKit/VideoToolbox on macOS, PipeWire/VAAPI on Linux, DXGI/MediaFoundation on Windows) with per-app audio exclusion to prevent voice echo during Meet sessions.
- **Zero-Trust Input Control:** HID scancode injection guarded by a host-side `PermissionGuard` (view-only by default, explicit host grant/revoke, instant local panic cut).
- **Integrated Meet (1-on-1 & Small Group):** Host-embedded Pion Mini-SFU supporting 3–6 simultaneous voice/video participants without external media servers.
- **Presence & Chat:** Real-time room chat and participant presence backed by Tailscale `WhoIs` identity (or Host Approval Gate for guest browser users).
- **Safe Clipboard Sync:** Bidirectional text/image sync with SHA-256 loop prevention, sensitive password-manager skip flags, and configurable payload caps.
- **Resumable File Transfer:** DataChannel transfer offers + resumable HTTPS chunked upload/download over Tailscale with SHA-256 integrity verification.
- **Two Zero-CLI Connection Modes:**
  1. **Private Tailnet:** Embedded `tsnet.ListenTLS` with automatic `WhoIs` verification, optional `127.0.0.1` loopback proxy / direct IP dialing to bypass broken OS DNS (e.g. NextDNS), and optional Tailscale REST API v2 `device-invites` for one-click cross-tailnet sharing.
  2. **Guest Browser Meet / Support:** On-demand temporary `tsnet.ListenFunnel` serving signaling + web UI behind a random room token, 6-digit PIN, and Host Approval Gate popup, then upgrading to direct WebRTC P2P.

## Monorepo Layout

```text
tailassist/
├── apps/
│   ├── agent/         # Headless Go daemon/CLI (--dev-local works out of the box)
│   ├── desktop/       # Wails v3 desktop shell (//go:build wails + clean fallback)
│   └── web/           # React + TypeScript + Tailwind CSS v4 + Vite UI
├── packages/
│   └── protocol/      # @tailassist/protocol shared TypeScript wire types
├── internal/
│   ├── config/        # Typed runtime config, paths, env overrides, defaults
│   ├── protocol/      # Go wire structs + JSON validation mirroring packages/protocol
│   ├── tailnet/       # tsnet Node interface, WhoIs, ListenTLS/Funnel, device-invites, LocalDev
│   ├── signaling/     # Room + PIN + Host Approval Gate state machine & HTTP/WS API
│   ├── rtc/           # WebRTC PeerConnection, Host Mini-SFU & DataChannel router
│   ├── capture/       # Cross-platform screen/audio capture interface & OS stubs
│   ├── input/         # HID injector interface + PermissionGuard (panic revoke)
│   ├── clipboard/     # Clipboard syncer interface + SHA-256 LoopGuard
│   ├── files/         # Transfer offer/approval manager + resumable SHA-256 transfers
│   ├── storage/       # SQLite repository interface + schema.sql
│   └── webui/         # Dual-mode embed (!embedui fallback, embedui embeds dist/)
├── docs/              # Architecture, protocol specification, and MVP roadmap
└── scripts/           # Full verification scripts
```

## Quickstart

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

### Run Locally (`--dev-local`)

```bash
# Option A: Run the built binary with the embedded React dashboard
./bin/tailassist-agent --dev-local --addr 127.0.0.1:7443

# Option B: Develop frontend with Vite HMR + live Go backend
make dev-agent   # terminal 1 (127.0.0.1:7443)
make dev-web     # terminal 2 (http://127.0.0.1:5173, proxies /api to :7443)
```

Open `http://127.0.0.1:7443` (or `:5173` during frontend HMR) to inspect the TailAssist Host Dashboard, create rooms with 6-digit PINs, simulate guest join requests, and exercise the Host Approval Gate.

## Documentation

- [Architecture Blueprint](docs/architecture.md)
- [Wire Protocol Specification](docs/protocol.md)
- [MVP Roadmap & Open-Source Release Checklist](docs/roadmap.md)
