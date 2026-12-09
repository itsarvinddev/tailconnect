# TailAssist Desktop Packaging & Signing Manifests

This directory contains platform metadata required to package and sign `tailassist-desktop` and `tailassist-agent` for release distributions.

## macOS (`.app` / `.dmg` / Notarization)

- `darwin/Info.plist`: Declares `LSMinimumSystemVersion` (`13.0` for ScreenCaptureKit) and TCC usage strings for Screen Recording, Accessibility, Microphone, and Camera.
- `darwin/entitlements.plist`: Hardened Runtime entitlements (`com.apple.security.network.client`, `com.apple.security.network.server`, audio/camera input) compatible with `codesign --options runtime` and `xcrun notarytool submit`.

## Linux (`.AppImage` / `.deb` / systemd)

- `linux/tailassist.desktop`: Freedesktop menu launcher entry.
- `linux/99-tailassist-uinput.rules`: Grants non-root `input` group access to `/dev/uinput` so virtual mouse/keyboard HID injection works without running TailAssist as `root`.

## Windows (MSIX / NSIS)

- `windows/tailassist.manifest`: Sets `PerMonitorV2` DPI awareness so normalized pointer coordinates `[0.0, 1.0]` map accurately across mixed-DPI multi-monitor setups, and runs as `asInvoker` (least privilege).

## Reproducible Releases & Auto-Update Manifest

GitHub Actions (`.github/workflows/release.yml`) builds stripped, reproducible (`CGO_ENABLED=0 -trimpath`) archives with `SHA256SUMS.txt` and `update-manifest.json` attached to draft GitHub Releases.
