---

name: tailassist
description: Autonomously install, configure networking, start, inspect, and troubleshoot the TailConnect remote desktop + Meet host via its plain-text CLI.
---

# TailConnect Agent Skill

TailConnect is an open-source (Apache-2.0, `https://github.com/itsarvinddev/tailconnect`) serverless remote desktop and integrated Meet host. Each machine runs one self-contained binary that brings its own Tailscale node (`tsnet`), WebRTC media engine (1-on-1 or a 3–6 person Mini-SFU), and an embedded web UI, so viewers open a URL in any browser with no viewer app, no relay account, and no port forwarding.

Supported hosts: Linux (Wayland PipeWire + X11), macOS, Windows.

## Principles

- **Reply in the user's language.**
- **Be fully agentic.** Install, configure, verify, and troubleshoot without stopping to ask, except for account login, OS permission prompts, or a genuine network choice.
- **Explain simply when needed.** TailConnect has no relay server: remote access outside the LAN uses the user's own private Tailscale "virtual LAN cable".

## 1. Network choice

- If an active mesh/VPN exists (Tailscale → tailnet mode), reuse it.
- Otherwise ask the user to choose before finishing setup:
  1. **Local LAN only** — no VPN; viewers must be on the same network.
  2. **Remote access via Tailscale** — free personal tier, automatic HTTPS.

## 2. Install & configure

- Build or download `tailassist-agent` (headless) or `tailassist-desktop` (desktop shell). Verify the SHA-256 against `update-manifest.json` before running an update artifact.
- Discover commands with `tailassist-agent help`. Read the plain-text `Key: Value` output directly — there is no JSON mode to parse.
- Start the host:

  ```sh
  tailassist-agent --hostname my-workstation
  ```

  For a fast offline check with no Tailscale login, add `--dev-local`.
- Verify with `tailassist-agent status`. It reports Device, Version, Platform, Mode, Status, URL, Tailnet addresses, active rooms, wakeable peers, and an `Action required:` list.

### Key environment variables

| Variable                                             | Purpose                                                           |
| ---------------------------------------------------- | ----------------------------------------------------------------- |
| `TAILASSIST_MODE`                                    | `dev-local` (no tsnet) or `tailnet` (default for packaged builds) |
| `TAILASSIST_ADDR`                                    | Local dashboard address, default `127.0.0.1:7443`                 |
| `TAILASSIST_HOSTNAME`                                | Host display name                                                 |
| `TAILASSIST_ENABLE_FUNNEL`                           | Allow on-demand public Guest Funnel                               |
| `TAILASSIST_STUN_URLS`                               | STUN servers; set empty to disable                                |
| `TAILASSIST_TURN_URLS` / `_USERNAME` / `_CREDENTIAL` | TURN relay for hard NAT                                           |
| `TAILASSIST_FORCE_RELAY`                             | Force TURN relay                                                  |
| `TAILASSIST_HOST_LOGINS`                             | Extra tailnet logins allowed to use host-only routes              |
| `TAILASSIST_TRANSFER_DESTINATIONS`                   | `downloads,desktop,clipboard,window` (default) or `none`          |
| `TAILASSIST_NO_TELEMETRY` / `DO_NOT_TRACK`           | Unconditionally disable telemetry                                 |

## 3. Handoff (never stop at "installed")

- Share the ready URL from `tailassist-agent url`, or open the local dashboard at `http://127.0.0.1:7443` for the QR code, room PINs, and the Host Approval Gate.
- Explain the viewer's network requirement:
  - **Tailnet:** the viewing device needs Tailscale on the same account, then open the URL in any browser.
  - **LAN:** same Wi-Fi/intranet only; it will not load over cellular.
- Mention that the host holds an idle-sleep inhibit while a room is open, and that a display is woken automatically when a viewer connects.
- Incoming file transfers still require explicit host approval before any byte is written.

## 4. Inspecting and operating

```sh
tailassist-agent status                      # everything at once
tailassist-agent url                         # shareable URL only
tailassist-agent wake <peer|mac> [--broadcast <ip>]
tailassist-agent update                      # report an available release
```

`wake` accepts a tailnet peer name or a `XX:XX:XX:XX:XX:XX` MAC. When the target is not on a LAN this host can reach, the packet is relayed through an online TailConnect peer that is on that segment.

### Optional services, displays and updates

```sh
tailassist-agent display list
tailassist-agent display add --width 1920 --height 1080 --hz 60
tailassist-agent display mode <id> --width 1920 --height 1080 --hz 60
tailassist-agent display remove <id>
tailassist-agent secure-desktop status
tailassist-agent update --apply
```

`update --apply` binds installation to the checked version, refuses active rooms,
verifies the package and restarts with rollback if startup fails. Managed or
protected installations report that the regular OS installer is required.

`secure-desktop install|remove|settings` and `display install-driver` are optional
local setup actions for requested lock/UAC access or Windows virtual outputs.
They require OS approval and never grant remote control by themselves. On macOS,
run setup against the native app's running host; standalone headless agents report
that the native app must be opened for Service Management approval. Keep them
disabled unless the owner wants those capabilities. Report actual readiness and
approval hints; do not describe compilation as native runtime validation.
See [Mac helper details](docs/macos-remote-unlock.md) and
[Windows service details](apps/windows-service/README.md).

## 5. Troubleshooting

- **Lag or a relay path.** `tailassist-agent status` plus `tailscale status` and `tailscale netcheck`. A `DERP (<region>)` path means media is relayed; the session still works but with added latency.
- **Page loads but ICE stalls at `checking`.** The web UI and signaling use TCP, while WebRTC media uses ephemeral peer-to-peer UDP. Allow both from viewer to host.
- **Private tailnet rooms stay on the tunnel.** In `private_tailnet` mode the host only advertises Tailscale addresses (`100.64.0.0/10`, `fd7a:115c:a1e0::/48`) and refuses non-tailnet remote candidates. `guest_funnel` rooms deliberately keep public candidates so internet viewers can connect.
- **Fix order:** proxy/TUN/VPN conflicts (bypass `100.64.0.0/10`, `fd7a:115c:a1e0::/48`, UDP `41641`) → IPv6 → router UPnP/NAT-PMP.
- **Network safety.** Ask before changing firewall, proxy, VPN, or router settings. Scope firewall rules to the TailConnect binary and the required ports. Change one setting at a time and revert immediately if connectivity or an existing VPN breaks.
- **Capture and input.** `status` prints the capture and input hints when a subsystem is not ready (for example `/dev/uinput` write access on Linux, or Screen Recording / Accessibility on macOS).

## 6. Escalating suspected code bugs

1. Prepare a **redacted** report: reproduction steps, a minimal test case, exact error text, OS/arch, TailConnect version, viewer device/browser, `tailassist-agent status` output, and the desired behaviour. Never include code patches.
2. **Always redact** private/LAN/public IPs, tailnet DNS names, emails, room tokens, and 6-digit PINs as `<redacted>`.
3. Check `https://github.com/itsarvinddev/tailconnect/issues` for an existing report before opening a new one.
