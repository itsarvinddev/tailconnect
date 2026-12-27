# TailConnect Desktop Packaging & Signing Manifests

This directory contains platform metadata, icons, and installer definitions used by `scripts/package-{macos,linux,windows}.sh` and `.github/workflows/release.yml` to package `tailconnect-desktop` and `tailconnect-agent`.

## Desktop App Icons (`icons/`)

The website, app and icon generator share the [Pointer T artwork](../../web/src/components/pointer-t.json).
Run this command from the repository root to regenerate the desktop, PWA and website icons
using only Node built-ins.

```bash
make gen-icons
```

## macOS (`.app` / `.dmg` / Notarization)

- `darwin/Info.plist`: Declares `LSMinimumSystemVersion` (`13.0` for ScreenCaptureKit), `CFBundleIconFile`, and TCC usage strings for Screen Recording, Accessibility, Microphone, and Camera.
- `darwin/entitlements.plist`: Hardened Runtime entitlements (`com.apple.security.network.client`, `com.apple.security.network.server`, audio/camera input) compatible with `codesign --options runtime` and `xcrun notarytool submit`.
- Run `make package-macos VERSION=v0.5.0` to build the update archive and, on macOS, a disk image. Set `APPLE_SIGN_IDENTITY` to sign automatically.
- For a new installation, drag `TailConnect.app` from the disk image into Applications. The `.app.tar.gz` update archive keeps the bundle name `TailAssist.app` so existing clients can install updates.

## Linux (`.deb` / Portable `.tar.gz` / systemd)

- `linux/tailconnect.desktop`: Freedesktop menu launcher entry.
- `linux/70-tailconnect-uinput.rules`: Grants the logged-in local seat user (`uaccess`) and members of the `input` group write access to `/dev/uinput` so virtual mouse/keyboard HID injection works without running TailConnect as `root`.
- `linux/tailconnect-uinput.conf`: `modules-load.d` entry so the kernel loads `uinput` at boot.
- `linux/tailconnect-agent.service`: `systemd --user` unit for always-on headless TailConnect (`systemctl --user enable --now tailconnect-agent`). The packages also install it under its earlier name `tailconnect-agent.service`, so a unit enabled before 0.2.22 keeps starting.
- Packaging command: `make package-linux VERSION=v0.5.0` (outputs `.deb` + portable `.tar.gz`).

## Windows (`.zip` / PerMonitorV2 Manifest / NSIS & PowerShell Installer)

- `windows/tailconnect.manifest`: Side-by-side `PerMonitorV2` DPI awareness manifest (`tailconnect-desktop.exe.manifest`) so normalized pointer coordinates `[0.0, 1.0]` map accurately across mixed-DPI multi-monitor setups, running as `asInvoker` (least privilege).
- `windows/Install-TailConnect.ps1`: Zero-UAC per-user PowerShell installer/uninstaller included in the portable `.zip`.
- `windows/installer.nsi`: Per-user NSIS installer script (`makensis`) for producing signed Windows `Setup.exe` installers. It asks once whether to allow the app through Windows Firewall, which needs administrator approval; a silent install skips the question.
- Packaging command: `make package-windows VERSION=v0.5.0` (outputs `.zip`, plus `-setup.exe` when `makensis` is installed).

## Reproducible Releases & Auto-Update Manifest

GitHub Actions (`.github/workflows/release.yml`) runs lint, typechecks, web + worker + Go `-race` tests, builds stripped reproducible (`CGO_ENABLED=0 -trimpath`) native packages for Linux, macOS, and Windows, and attaches `SHA256SUMS.txt` and `update-manifest.json` to draft GitHub Releases.
