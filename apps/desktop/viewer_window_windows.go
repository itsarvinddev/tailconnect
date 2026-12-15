//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"golang.org/x/sys/windows/registry"

	"github.com/itsarvinddev/tailconnect/internal/signaling"
)

func windowsAppPath(exe string) string {
	for _, root := range []registry.Key{registry.CURRENT_USER, registry.LOCAL_MACHINE} {
		k, err := registry.OpenKey(root, `SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths\`+exe, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		value, _, err := k.GetStringValue("")
		_ = k.Close()
		if err == nil && strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func windowsFileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func openViewerWindow(_ context.Context, url, _ string) error {
	if !openWindowsWindow(viewerWindow, url) {
		return signaling.ErrViewerWindowUnsupported
	}
	return nil
}

func openAppWindowNative(url string) bool {
	return openWindowsWindow(dashboardWindow, url)
}

func openWindowsWindow(kind windowKind, target string) bool {
	return launchWindow(kind, target, startWindowChild, startChromiumWindow, openDefaultBrowserNative, func() {
		fmt.Fprintln(os.Stderr, "TailConnect WebView2 window unavailable, falling back to the browser")
	})
}

func startChromiumWindow(args []string) bool {
	path := resolveWindowsViewerBrowser(os.Getenv, windowsFileExists, windowsAppPath)
	if path == "" {
		return false
	}
	cmd := exec.Command(path, args...)
	if err := cmd.Start(); err != nil {
		return false
	}
	go func() { _ = cmd.Wait() }()
	return true
}
