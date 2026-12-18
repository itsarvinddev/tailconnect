# TailConnect desktop launcher

[The shared runner](runtime.go) starts the Go host, selects a dashboard address and coordinates windows. It serves the React interface from [apps/web](../web) through the embedded [web bundle](../../internal/webui). The product website and [TailConnect Docs](https://tailconnect.com/docs) have their own distribution.

## Packaged windows

| Platform | Where to look                                                                                                                                                                   |
| -------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| macOS    | The Swift application hosts WKWebView. [Viewer window requests](viewer_window_darwin.go) hand off to the native app.                                                            |
| Windows  | The [WebView2 host](webview_windows.go) and [window frame](window_frame_windows.go) open separate dashboard and session windows where supported.                                |
| Linux    | [Browser launch](open_browser.go) and the [session launcher](viewer_window_other.go) use an installed browser. App-window and focus behavior depend on the browser and desktop. |

[main.go](main.go) is the default entry point. The optional [Wails entry point](wails_app.go) selects the same runner with a different shell name. See the [architecture notes](https://tailconnect.com/docs/developers/architecture) for platform interactions and the [package guide](https://tailconnect.com/docs/developers/packaging) for release builds.

## Making a change

Run `go test ./apps/desktop` from the repository root. Use `make build` to refresh the bundled dashboard and binaries. Rebuilding the source tree leaves an installed application unchanged.

For window changes, check opening a meeting, returning to the dashboard, restoring a minimized call and leaving it. Verify the microphone, camera and sharing indicators on the dashboard at each step. A cross-build checks compilation only. Record which desktop environments you actually tried.
