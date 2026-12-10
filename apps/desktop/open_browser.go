package main

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// shouldAutoOpenBrowser reports whether tailassist-desktop should launch the
// user's default browser to the local Host Dashboard on startup.
func shouldAutoOpenBrowser(noOpenFlag bool, getenv func(string) string) bool {
	if noOpenFlag {
		return false
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	if strings.TrimSpace(getenv("TAILASSIST_NO_OPEN")) == "1" || strings.TrimSpace(getenv("CI")) != "" {
		return false
	}
	if runtime.GOOS == "linux" {
		if strings.TrimSpace(getenv("DISPLAY")) == "" && strings.TrimSpace(getenv("WAYLAND_DISPLAY")) == "" {
			return false
		}
	}
	return true
}

// openBrowserCommand returns the OS command and arguments to open url in the
// default desktop browser without requiring a terminal.
func openBrowserCommand(goos, url string) (string, []string) {
	switch goos {
	case "darwin":
		return "open", []string{url}
	case "windows":
		return "rundll32", []string{"url.dll,FileProtocolHandler", url}
	default:
		return "xdg-open", []string{url}
	}
}

func openBrowserAsync(url string) {
	bin, args := openBrowserCommand(runtime.GOOS, url)
	path, err := exec.LookPath(bin)
	if err != nil {
		return
	}
	cmd := exec.Command(path, args...)
	if err := cmd.Start(); err == nil {
		go func() { _ = cmd.Wait() }()
	}
}

// openBrowserSync waits briefly for the OS URL opener to hand off the URL
// before the launcher process exits (used on single-instance relaunch).
func openBrowserSync(url string) {
	bin, args := openBrowserCommand(runtime.GOOS, url)
	path, err := exec.LookPath(bin)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	_ = cmd.Run()
}
