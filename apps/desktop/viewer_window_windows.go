//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"

	"golang.org/x/sys/windows/registry"

	"github.com/itsarvinddev/tailassist/internal/signaling"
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

// openViewerWindow opens a session viewer as a Chrome, Edge or Brave app window.
func openViewerWindow(_ context.Context, url, _ string) error {
	path := resolveWindowsViewerBrowser(os.Getenv, windowsFileExists, windowsAppPath)
	if path == "" {
		return signaling.ErrViewerWindowUnsupported
	}
	cmd := exec.Command(path, windowsViewerWindowArgs(url)...)
	if err := cmd.Start(); err != nil {
		return errors.New("could not start the viewer window browser")
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
