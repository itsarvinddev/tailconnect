package main

import (
	"os/exec"
	"strings"
)

// resolveViewerWindowCommandForDesktop builds the Linux Chromium-family
// --app launch for a session viewer window. It shares the dashboard's
// isolated profile but uses its own window class. No Chromium-family
// browser means no viewer window: it never falls back to a browser tab.
func resolveViewerWindowCommandForDesktop(url, defaultDesktop string, lookPath func(string) (string, error)) (string, []string) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	for _, bin := range preferredLinuxChromiumCandidates(defaultDesktop) {
		p, err := lookPath(bin)
		if err != nil {
			continue
		}
		args := []string{
			"--app=" + withShellParam(url, "linux"),
			"--class=tailassist-viewer",
			"--window-size=1440,900",
			"--new-window",
			"--no-first-run",
			"--no-default-browser-check",
		}
		if profileDir := appWindowProfileDir(); profileDir != "" {
			args = append(args, "--user-data-dir="+profileDir)
		}
		return p, args
	}
	return "", nil
}

var windowsViewerBrowsers = []struct {
	exe string
	dir string // under each of windowsViewerRoots
}{
	{"chrome.exe", `Google\Chrome\Application`},
	{"msedge.exe", `Microsoft\Edge\Application`},
	{"brave.exe", `BraveSoftware\Brave-Browser\Application`},
}

var windowsViewerRoots = []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"}

// resolveWindowsViewerBrowser finds an installed Chrome, Edge or Brave via
// the App Paths registry key (appPath) or the standard install folders.
func resolveWindowsViewerBrowser(getenv func(string) string, exists func(string) bool, appPath func(exe string) string) string {
	for _, b := range windowsViewerBrowsers {
		if appPath != nil {
			if p := strings.Trim(strings.TrimSpace(appPath(b.exe)), `"`); p != "" && exists(p) {
				return p
			}
		}
		for _, root := range windowsViewerRoots {
			base := strings.TrimRight(strings.TrimSpace(getenv(root)), `\/`)
			if base == "" {
				continue
			}
			if p := base + `\` + b.dir + `\` + b.exe; exists(p) {
				return p
			}
		}
	}
	return ""
}

func windowsViewerWindowArgs(url string) []string {
	return []string{"--app=" + withShellParam(url, "windows"), "--window-size=1440,900"}
}

// windowsDashboardWindowArgs opens the dashboard as a chromeless app window
// (no tabs, no address bar) in an installed Chrome, Edge or Brave.
func windowsDashboardWindowArgs(url string) []string {
	return []string{"--app=" + withShellParam(url, "windows"), "--window-size=1280,820", "--no-first-run", "--no-default-browser-check"}
}
