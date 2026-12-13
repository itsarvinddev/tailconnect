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

// preferredLinuxChromiumCandidates returns the Chromium-family executable search
// order for the Linux desktop app window, prioritizing the user's configured
// default browser when it is Chromium-based.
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

// resolveDesktopWindowCommand prefers launching a dedicated chromeless desktop
// app window (--app=<url> with isolated profile and TailAssist WM class so it
// opens like a native desktop app with no URL bar or browser tabs and groups
// under the TailAssist icon in the Linux dock), falling back cleanly to the OS
// default opener when no Chromium-family runtime is installed.
func resolveDesktopWindowCommand(goos, target string, lookPath func(string) (string, error)) (string, []string) {
	defaultDesktop := ""
	if goos == "linux" {
		defaultDesktop = detectLinuxDefaultDesktopFile()
	}
	return resolveDesktopWindowCommandForDesktop(goos, target, defaultDesktop, lookPath)
}

// appWindowProfileDir returns the isolated Chromium profile shared by the
// dashboard and viewer app windows, creating it when needed.
func appWindowProfileDir() string {
	cfgDir, err := os.UserConfigDir()
	if err != nil || cfgDir == "" {
		return ""
	}
	profileDir := filepath.Join(cfgDir, "tailassist", "app-window")
	_ = os.MkdirAll(profileDir, 0o700)
	return profileDir
}

// withShellParam marks url as opened by a desktop shell window of the given
// kind ("linux", "windows", "mac"), so the web UI behaves like an app there:
// no text selection on labels, no browser menu or shortcuts. A URL that does
// not parse is returned unchanged.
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
					"--name=TailAssist",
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
	if runtime.GOOS == "windows" && (openAppWindowNative(target) || openDefaultBrowserNative(target)) {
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

// openBrowserSync opens or focuses the standalone TailAssist window before a
// single-instance launcher process exits.
func openBrowserSync(target string) {
	if runtime.GOOS == "windows" && (openAppWindowNative(target) || openDefaultBrowserNative(target)) {
		return
	}
	path, args := resolveDesktopWindowCommand(runtime.GOOS, target, exec.LookPath)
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
	if attr := browserCmdSysProcAttr(); attr != nil {
		cmd.SysProcAttr = attr
	}
	_ = cmd.Run()
}
