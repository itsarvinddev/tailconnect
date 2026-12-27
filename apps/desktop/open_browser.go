package main

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/config"
)

type linuxBrowserHost struct {
	lookPath     func(string) (string, error)
	exists       func(string) bool
	evalSymlinks func(string) (string, error)
	readFile     func(string) ([]byte, error)
	getenv       func(string) string
	homeDir      func() (string, error)
}

func defaultLinuxBrowserHost(lookPath func(string) (string, error)) linuxBrowserHost {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	return linuxBrowserHost{
		lookPath: lookPath,
		exists: func(path string) bool {
			st, err := os.Stat(path)
			return err == nil && !st.IsDir()
		},
		evalSymlinks: filepath.EvalSymlinks,
		readFile:     os.ReadFile,
		getenv:       os.Getenv,
		homeDir:      os.UserHomeDir,
	}
}

func lookPathOnlyLinuxBrowserHost(lookPath func(string) (string, error)) linuxBrowserHost {
	if lookPath == nil {
		return defaultLinuxBrowserHost(nil)
	}
	return linuxBrowserHost{
		lookPath:     lookPath,
		exists:       func(string) bool { return false },
		evalSymlinks: func(p string) (string, error) { return p, nil },
		readFile:     func(string) ([]byte, error) { return nil, os.ErrNotExist },
		getenv:       func(string) string { return "" },
		homeDir:      func() (string, error) { return "", os.ErrNotExist },
	}
}

func shouldAutoOpenBrowser(noOpenFlag bool, getenv func(string) string) bool {
	if noOpenFlag {
		return false
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	if strings.TrimSpace(getenv("TAILCONNECT_NO_OPEN")) == "1" || strings.TrimSpace(getenv("CI")) != "" {
		return false
	}
	if runtime.GOOS == "linux" {
		if strings.TrimSpace(getenv("DISPLAY")) == "" && strings.TrimSpace(getenv("WAYLAND_DISPLAY")) == "" {
			return false
		}
	}
	return true
}

func openBrowserCommand(goos, target string) (string, []string) {
	switch goos {
	case "darwin":
		return "open", []string{target}
	case "windows":
		return "rundll32", []string{"url.dll,FileProtocolHandler", target}
	default:
		return "xdg-open", []string{target}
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
	return prioritizeUnique(preferred, base)
}

func preferredLinuxFlatpakChromiumIDs(defaultDesktop string) []string {
	base := []string{
		"com.google.Chrome",
		"org.chromium.Chromium",
		"com.brave.Browser",
		"com.microsoft.Edge",
		"com.vivaldi.Vivaldi",
		"io.github.ungoogled_software.ungoogled_chromium",
	}
	d := strings.ToLower(strings.TrimSpace(defaultDesktop))
	var preferred []string
	switch {
	case strings.Contains(d, "brave"):
		preferred = []string{"com.brave.Browser"}
	case strings.Contains(d, "edge"):
		preferred = []string{"com.microsoft.Edge"}
	case strings.Contains(d, "vivaldi"):
		preferred = []string{"com.vivaldi.Vivaldi"}
	case strings.Contains(d, "chromium"):
		preferred = []string{"org.chromium.Chromium", "io.github.ungoogled_software.ungoogled_chromium"}
	case strings.Contains(d, "chrome"):
		preferred = []string{"com.google.Chrome"}
	}
	return prioritizeUnique(preferred, base)
}

func preferredLinuxSnapChromiumPaths(defaultDesktop string) []string {
	base := []string{
		"/snap/bin/chromium",
		"/snap/bin/brave",
		"/snap/bin/vivaldi",
	}
	d := strings.ToLower(strings.TrimSpace(defaultDesktop))
	var preferred []string
	switch {
	case strings.Contains(d, "brave"):
		preferred = []string{"/snap/bin/brave"}
	case strings.Contains(d, "vivaldi"):
		preferred = []string{"/snap/bin/vivaldi"}
	case strings.Contains(d, "chromium"):
		preferred = []string{"/snap/bin/chromium"}
	}
	return prioritizeUnique(preferred, base)
}

func prioritizeUnique(preferred, base []string) []string {
	if len(preferred) == 0 {
		return base
	}
	seen := make(map[string]struct{}, len(base))
	out := make([]string, 0, len(base))
	for _, item := range preferred {
		if _, ok := seen[item]; !ok {
			seen[item] = struct{}{}
			out = append(out, item)
		}
	}
	for _, item := range base {
		if _, ok := seen[item]; !ok {
			seen[item] = struct{}{}
			out = append(out, item)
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

func isSandboxedLinuxBrowser(binPath string, host linuxBrowserHost) bool {
	p := strings.TrimSpace(binPath)
	if p == "" {
		return false
	}
	if strings.HasPrefix(p, "/snap/") || strings.Contains(p, "/flatpak/exports/bin/") || path.Base(p) == "flatpak" {
		return true
	}
	if host.evalSymlinks != nil {
		if resolved, err := host.evalSymlinks(p); err == nil {
			if strings.HasPrefix(resolved, "/snap/") || path.Base(resolved) == "snap" {
				return true
			}
		}
	}
	// Ubuntu ships /usr/bin/chromium-browser as a shell wrapper that execs snap, which denies writes to hidden ~/.config paths.
	if host.readFile != nil {
		if raw, err := host.readFile(p); err == nil && len(raw) > 0 && len(raw) <= 8192 && bytes.HasPrefix(raw, []byte("#!")) {
			text := string(raw)
			if strings.Contains(text, "/snap/bin/") || strings.Contains(text, "snap run") {
				return true
			}
		}
	}
	return false
}

func linuxChromiumWaylandFlag(host linuxBrowserHost) string {
	if host.getenv == nil {
		return ""
	}
	if strings.TrimSpace(host.getenv("WAYLAND_DISPLAY")) == "" {
		return ""
	}
	// Pure Wayland sessions without XWayland require Ozone Wayland; on hybrid NVIDIA+XWayland desktops, keep the browser default to avoid older driver sync glitches.
	if strings.TrimSpace(host.getenv("DISPLAY")) == "" || host.exists == nil || !host.exists("/dev/nvidia0") {
		return "--ozone-platform-hint=auto"
	}
	return ""
}

func resolveLinuxChromiumCommand(defaultDesktop string, baseArgs []string, host linuxBrowserHost) (string, []string) {
	appendCommon := func(prefix []string, sandboxed bool) []string {
		args := append(prefix, baseArgs...)
		if flag := linuxChromiumWaylandFlag(host); flag != "" {
			args = append(args, flag)
		}
		if !sandboxed {
			if profileDir := appWindowProfileDir(); profileDir != "" {
				args = append(args, "--user-data-dir="+profileDir)
			}
		}
		return args
	}

	for _, bin := range preferredLinuxChromiumCandidates(defaultDesktop) {
		if p, err := host.lookPath(bin); err == nil {
			return p, appendCommon(nil, isSandboxedLinuxBrowser(p, host))
		}
	}
	if host.exists != nil {
		for _, snapPath := range preferredLinuxSnapChromiumPaths(defaultDesktop) {
			if host.exists(snapPath) {
				return snapPath, appendCommon(nil, true)
			}
		}
		var flatpakDirs []string
		if host.homeDir != nil {
			if home, err := host.homeDir(); err == nil && home != "" {
				flatpakDirs = append(flatpakDirs, path.Join(home, ".local", "share", "flatpak", "exports", "bin"))
			}
		}
		flatpakDirs = append(flatpakDirs, "/var/lib/flatpak/exports/bin")
		flatpakBin, flatpakErr := host.lookPath("flatpak")
		for _, appID := range preferredLinuxFlatpakChromiumIDs(defaultDesktop) {
			for _, dir := range flatpakDirs {
				exportBin := path.Join(dir, appID)
				if !host.exists(exportBin) {
					continue
				}
				if flatpakErr == nil && flatpakBin != "" {
					return flatpakBin, appendCommon([]string{"run", appID}, true)
				}
				return exportBin, appendCommon(nil, true)
			}
		}
	}
	return "", nil
}

func resolveLinuxFallbackBrowserCommand(target string, lookPath func(string) (string, error)) (string, []string) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	if p, err := lookPath("xdg-open"); err == nil {
		return p, []string{target}
	}
	if p, err := lookPath("gio"); err == nil {
		return p, []string{"open", target}
	}
	for _, bin := range []string{"firefox", "firefox-esr"} {
		if p, err := lookPath(bin); err == nil {
			return p, []string{target}
		}
	}
	return "", nil
}

func resolveDesktopWindowCommand(goos, target string, lookPath func(string) (string, error)) (string, []string) {
	defaultDesktop := ""
	if goos == "linux" {
		defaultDesktop = detectLinuxDefaultDesktopFile()
		return resolveDesktopWindowCommandWithHost(goos, target, defaultDesktop, defaultLinuxBrowserHost(lookPath))
	}
	return resolveDesktopWindowCommandForDesktop(goos, target, defaultDesktop, lookPath)
}

func appWindowProfilePath(dataDir string, userConfigDir func() (string, error)) string {
	if dataDir != "" {
		return filepath.Join(dataDir, "app-window")
	}
	cfgDir, err := userConfigDir()
	if err != nil || cfgDir == "" {
		return ""
	}
	return filepath.Join(config.DataDirIn(cfgDir), "app-window")
}

func appWindowProfileDir() string {
	profileDir := appWindowProfilePath(config.DataDirOverride(), os.UserConfigDir)
	if profileDir != "" {
		_ = os.MkdirAll(profileDir, 0o700)
	}
	return profileDir
}

func linuxShellName(headless bool, windowCommand string) string {
	switch {
	case headless:
		return "headless"
	case windowCommand == "":
		return "no-browser"
	case isLinuxFallbackLauncher(windowCommand):
		return "browser-fallback"
	}
	return "chromium-app-window"
}

func isAppWindowBrowserProcess(cmdline, profileDir string) bool {
	if profileDir == "" {
		return false
	}
	// Chromium rewrites its process title, so its /proc cmdline holds the arguments joined by spaces instead of NUL bytes.
	line := strings.ReplaceAll(strings.TrimRight(cmdline, "\x00"), "\x00", " ")
	if strings.Contains(line, " --type=") {
		return false
	}
	flag := " --user-data-dir=" + profileDir
	at := strings.Index(line, flag)
	if at < 0 {
		return false
	}
	rest := line[at+len(flag):]
	return rest == "" || strings.HasPrefix(rest, " ")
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
	return resolveDesktopWindowCommandWithHost(goos, target, defaultDesktop, lookPathOnlyLinuxBrowserHost(lookPath))
}

func resolveDesktopWindowCommandWithHost(goos, target, defaultDesktop string, host linuxBrowserHost) (string, []string) {
	if host.lookPath == nil {
		host.lookPath = exec.LookPath
	}
	if goos == "linux" {
		baseArgs := []string{
			"--app=" + withShellParam(target, "linux"),
			"--class=tailconnect",
			"--name=TailConnect",
			"--window-size=1280,820",
			"--new-window",
			"--no-first-run",
			"--no-default-browser-check",
		}
		if p, args := resolveLinuxChromiumCommand(defaultDesktop, baseArgs, host); p != "" {
			return p, args
		}
		return resolveLinuxFallbackBrowserCommand(target, host.lookPath)
	}
	bin, args := openBrowserCommand(goos, target)
	if p, err := host.lookPath(bin); err == nil {
		return p, args
	}
	return "", nil
}

func isLinuxFallbackLauncher(bin string) bool {
	switch path.Base(bin) {
	case "xdg-open", "gio", "firefox", "firefox-esr":
		return true
	}
	return false
}

func launchLinuxFallbackBrowser(target string) bool {
	path, args := resolveLinuxFallbackBrowserCommand(target, exec.LookPath)
	if path == "" {
		return false
	}
	cmd := exec.Command(path, args...)
	if attr := browserCmdSysProcAttr(); attr != nil {
		cmd.SysProcAttr = attr
	}
	if err := cmd.Start(); err == nil {
		go func() { _ = cmd.Wait() }()
		return true
	}
	return false
}

func openBrowserAsync(target string) {
	if runtime.GOOS == "windows" && openAppWindowNative(target) {
		return
	}
	path, args := resolveDesktopWindowCommand(runtime.GOOS, target, exec.LookPath)
	if path == "" {
		fmt.Fprintf(os.Stderr, "tailconnect-desktop: no desktop browser found; open %s in your browser.\n", target)
		return
	}
	cmd := exec.Command(path, args...)
	if attr := browserCmdSysProcAttr(); attr != nil {
		cmd.SysProcAttr = attr
	}
	startedAt := time.Now()
	if err := cmd.Start(); err != nil {
		if runtime.GOOS == "linux" && !isLinuxFallbackLauncher(path) && launchLinuxFallbackBrowser(target) {
			return
		}
		fmt.Fprintf(os.Stderr, "tailconnect-desktop: could not launch browser (%v); open %s manually.\n", err, target)
		return
	}
	go func() {
		waitErr := cmd.Wait()
		if waitErr != nil && runtime.GOOS == "linux" && !isLinuxFallbackLauncher(path) && time.Since(startedAt) < 1500*time.Millisecond {
			if !launchLinuxFallbackBrowser(target) {
				fmt.Fprintf(os.Stderr, "tailconnect-desktop: app window exited early (%v); open %s in your browser.\n", waitErr, target)
			}
		}
	}()
}

func openBrowserSync(target string) {
	if runtime.GOOS == "windows" && openAppWindowNative(target) {
		return
	}
	path, args := resolveDesktopWindowCommand(runtime.GOOS, target, exec.LookPath)
	if path == "" {
		fmt.Fprintf(os.Stderr, "tailconnect-desktop: no desktop browser found; open %s in your browser.\n", target)
		return
	}
	// Chromium --app stays in the foreground when starting a fresh profile, so launch detached instead of under CommandContext and pause briefly for handoff.
	if runtime.GOOS == "linux" && !isLinuxFallbackLauncher(path) {
		cmd := exec.Command(path, args...)
		if attr := browserCmdSysProcAttr(); attr != nil {
			cmd.SysProcAttr = attr
		}
		if err := cmd.Start(); err != nil {
			if !launchLinuxFallbackBrowser(target) {
				fmt.Fprintf(os.Stderr, "tailconnect-desktop: could not launch browser (%v); open %s manually.\n", err, target)
			}
			return
		}
		time.Sleep(150 * time.Millisecond)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	if attr := browserCmdSysProcAttr(); attr != nil {
		cmd.SysProcAttr = attr
	}
	if err := cmd.Run(); err != nil && runtime.GOOS == "linux" {
		fmt.Fprintf(os.Stderr, "tailconnect-desktop: could not open browser (%v); open %s manually.\n", err, target)
	}
}
