package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// shouldAutoOpenBrowser reports whether tailassist-desktop should open the
// standalone desktop app window on startup.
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

// openBrowserCommand returns the default OS URL opener command.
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

// resolveDesktopWindowCommand prefers launching a dedicated chromeless desktop
// app window (--app=<url> with isolated profile and TailAssist WM class so it
// opens like a native desktop app with no URL bar or browser tabs and groups
// under the TailAssist icon in the Linux dock), falling back cleanly to the OS
// default opener when no Chromium-family runtime is installed.
func resolveDesktopWindowCommand(goos, url string, lookPath func(string) (string, error)) (string, []string) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	if goos == "linux" {
		candidates := []string{
			"google-chrome",
			"google-chrome-stable",
			"chromium",
			"chromium-browser",
			"brave-browser",
			"microsoft-edge",
		}
		for _, bin := range candidates {
			if p, err := lookPath(bin); err == nil {
				args := []string{
					"--app=" + url,
					"--class=tailassist",
					"--name=TailAssist",
					"--window-size=1280,820",
					"--new-window",
					"--no-first-run",
					"--no-default-browser-check",
				}
				if cfgDir, err := os.UserConfigDir(); err == nil && cfgDir != "" {
					profileDir := filepath.Join(cfgDir, "tailassist", "app-window")
					_ = os.MkdirAll(profileDir, 0o700)
					args = append(args, "--user-data-dir="+profileDir)
				}
				return p, args
			}
		}
	}
	bin, args := openBrowserCommand(goos, url)
	if p, err := lookPath(bin); err == nil {
		return p, args
	}
	return "", nil
}

func openBrowserAsync(url string) {
	path, args := resolveDesktopWindowCommand(runtime.GOOS, url, exec.LookPath)
	if path == "" {
		return
	}
	cmd := exec.Command(path, args...)
	if err := cmd.Start(); err == nil {
		go func() { _ = cmd.Wait() }()
	}
}

// openBrowserSync opens or focuses the standalone TailAssist window before a
// single-instance launcher process exits.
func openBrowserSync(url string) {
	path, args := resolveDesktopWindowCommand(runtime.GOOS, url, exec.LookPath)
	if path == "" {
		return
	}
	// On Linux, Chromium --app stays running in the foreground if no app window
	// is open yet, so start detached and give it a brief moment to hand off.
	if runtime.GOOS == "linux" && !strings.HasSuffix(path, "xdg-open") {
		cmd := exec.Command(path, args...)
		_ = cmd.Start()
		time.Sleep(150 * time.Millisecond)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	_ = cmd.Run()
}
