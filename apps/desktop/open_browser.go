package main

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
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
	_ = cmd.Start()
}
