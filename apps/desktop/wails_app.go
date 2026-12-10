//go:build wails

// Wails v3 native desktop entrypoint.
//
// Keeps CGO_ENABLED=0 portability on headless build/CI environments while exposing
// the complete Wails-bindable DesktopApp runtime (Status, TrayActions,
// PermissionChecklist, CreateQuickRoom, ToggleFunnel, PanicCut), embedded tsnet
// (:443 HTTPS + direct Tailscale IPv4 :80 fallback + 127.0.0.1 loopback proxy),
// and embedded React UI bridge.
//
// For native OS WebView packaging on developer workstations or macOS/Windows/Linux
// GUI builders with WebKitGTK / WebView2 / WKWebView installed, bind DesktopApp
// directly into github.com/wailsapp/wails/v3/pkg/application.New(...) using
// RootMux as the AssetServer Handler and TrayActions() for the system tray menu.
package main

import (
	"fmt"
	"os"
)

func main() {
	if err := runDesktopShell(os.Args[1:], desktopShellOptions{
		ShellName:       "wails-runtime",
		AutoOpenBrowser: false,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "tailassist-desktop (wails): %v\n", err)
		os.Exit(1)
	}
}
