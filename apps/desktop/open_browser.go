package main

import (
	"context"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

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

func preferredLinuxChromiumCandidates(defaultDesktop string) []string {
	base := []string{
		"google-chrome",
		"google-chrome-stable",
		"chromium",
		"chromium-browser",
		"brave-browser",
		"brave",
		"microsoft-edge",
		"microsoft-edge-stable",
		"vivaldi",
		"vivaldi-stable",
	}
	d := strings.ToLower(strings.TrimSpace(defaultDesktop))
	var preferred []string
	switch {
	case strings.Contains(d, "brave"):
		preferred = []string{"brave-browser", "brave"}
	case strings.Contains(d, "edge"):
		preferred = []string{"microsoft-edge", "microsoft-edge-stable"}
	case strings.Contains(d, "vivaldi"):
		preferred = []string{"vivaldi", "vivaldi-stable"}
	case strings.Contains(d, "chromium"):
		preferred = []string{"chromium", "chromium-browser"}
	case strings.Contains(d, "chrome"):
		preferred = []string{"google-chrome", "google-chrome-stable"}
	}
	if len(preferred) == 0 {
		return base
	}
	seen := make(map[string]struct{}, len(base))
	out := make([]string, 0, len(base))
	for _, bin := range preferred {
		if _, ok := seen[bin]; !ok {
			seen[bin] = struct{}{}
			out = append(out, bin)
		}
	}
	for _, bin := range base {
		if _, ok := seen[bin]; !ok {
			seen[bin] = struct{}{}
			out = append(out, bin)
		}
	}
	return out
}

func detectLinuxDefaultDesktopFile() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	if bin, err := exec.LookPath("xdg-settings"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
		out, err := exec.CommandContext(ctx, bin, "get", "default-web-browser").Output()
		cancel()
		if err == nil {
			if desktop := strings.TrimSpace(string(out)); desktop != "" {
				return desktop
			}
		}
	}
	if bin, err := exec.LookPath("xdg-mime"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
		out, err := exec.CommandContext(ctx, bin, "query", "default", "x-scheme-handler/https").Output()
		cancel()
		if err == nil {
			return strings.TrimSpace(string(out))
		}
	}
	return ""
}

func resolveDesktopWindowCommand(goos, target string, lookPath func(string) (string, error)) (string, []string) {
	defaultDesktop := ""
	if goos == "linux" {
		defaultDesktop = detectLinuxDefaultDesktopFile()
	}
	return resolveDesktopWindowCommandForDesktop(goos, target, defaultDesktop, lookPath)
}

func appWindowProfileDir() string {
	cfgDir, err := os.UserConfigDir()
	if err != nil || cfgDir == "" {
		return ""
	}
	profileDir := filepath.Join(cfgDir, "tailassist", "app-window")
	_ = os.MkdirAll(profileDir, 0o700)
	return profileDir
}

func withShellParam(rawURL, kind string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return rawURL
	}
	q := u.Query()
	q.Set("shell", kind)
	u.RawQuery = q.Encode()
	if u.Path == "" {
		u.Path = "/"
	}
	return u.String()
}

func resolveDesktopWindowCommandForDesktop(goos, target, defaultDesktop string, lookPath func(string) (string, error)) (string, []string) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	if goos == "linux" {
		candidates := preferredLinuxChromiumCandidates(defaultDesktop)
		for _, bin := range candidates {
			if p, err := lookPath(bin); err == nil {
				args := []string{
					"--app=" + withShellParam(target, "linux"),
					"--class=tailassist",
					"--name=TailConnect",
					"--window-size=1280,820",
					"--new-window",
					"--no-first-run",
					"--no-default-browser-check",
				}
				if profileDir := appWindowProfileDir(); profileDir != "" {
					args = append(args, "--user-data-dir="+profileDir)
				}
				return p, args
			}
		}
	}
	bin, args := openBrowserCommand(goos, target)
	if p, err := lookPath(bin); err == nil {
		return p, args
	}
	return "", nil
}

func openBrowserAsync(target string) {
	if runtime.GOOS == "windows" && openAppWindowNative(target) {
		return
	}
	path, args := resolveDesktopWindowCommand(runtime.GOOS, target, exec.LookPath)
	if path == "" {
		return
	}
	cmd := exec.Command(path, args...)
	if attr := browserCmdSysProcAttr(); attr != nil {
		cmd.SysProcAttr = attr
	}
	if err := cmd.Start(); err == nil {
		go func() { _ = cmd.Wait() }()
	}
}

func openBrowserSync(target string) {
	if runtime.GOOS == "windows" && openAppWindowNative(target) {
		return
	}
	path, args := resolveDesktopWindowCommand(runtime.GOOS, target, exec.LookPath)
	if path == "" {
		return
	}
	// Chromium --app stays in the foreground when starting a fresh profile, so launch detached instead of under CommandContext and pause briefly for handoff.
	if runtime.GOOS == "linux" && !strings.HasSuffix(path, "xdg-open") {
		cmd := exec.Command(path, args...)
		_ = cmd.Start()
		time.Sleep(150 * time.Millisecond)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	if attr := browserCmdSysProcAttr(); attr != nil {
		cmd.SysProcAttr = attr
	}
	_ = cmd.Run()
}
