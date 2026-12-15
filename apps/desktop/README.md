# TailConnect Desktop (`apps/desktop`)

`apps/desktop` is the cross-platform native desktop shell targeting **Wails v3**.

## Build Tag Architecture

- **Default build (`!wails`)**: `main.go` runs a clean browser-backed fallback HTTP server wired to the exact same `DesktopApp` runtime (`app.go`) and embedded `internal/webui` bundle. This guarantees `go build ./...` and `make build` pass on every machine and CI runner without requiring platform WebView toolkits.
- **Native Wails v3 build (`-tags wails`)**: `wails_app.go` isolates native Wails v3 application lifecycle, system tray menu, OS permission onboarding (Screen Recording / Accessibility on macOS, PipeWire Portal on Linux, DXGI/WASAPI on Windows), and global panic-revoke hotkey bindings (Milestone 4).

## Shared Frontend

Both the native Wails WebView and guest browsers render the single React + TypeScript + Tailwind v4 app compiled from `apps/web` into `internal/webui/dist`.
