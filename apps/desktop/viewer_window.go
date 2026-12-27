package main

import (
	"os/exec"
	"strings"
)

func resolveViewerWindowCommandForDesktop(url, defaultDesktop string, lookPath func(string) (string, error)) (string, []string) {
	return resolveViewerWindowCommandWithHost(url, defaultDesktop, lookPathOnlyLinuxBrowserHost(lookPath))
}

func resolveViewerWindowCommandWithHost(url, defaultDesktop string, host linuxBrowserHost) (string, []string) {
	if host.lookPath == nil {
		host.lookPath = exec.LookPath
	}
	baseArgs := []string{
		"--app=" + withShellParam(url, "linux"),
		"--class=tailconnect-viewer",
		"--window-size=1440,900",
		"--new-window",
		"--no-first-run",
		"--no-default-browser-check",
	}
	return resolveLinuxChromiumCommand(defaultDesktop, baseArgs, host)
}

var windowsViewerBrowsers = []struct {
	exe    string
	relDir string
}{
	{"chrome.exe", `Google\Chrome\Application`},
	{"msedge.exe", `Microsoft\Edge\Application`},
	{"brave.exe", `BraveSoftware\Brave-Browser\Application`},
}

var windowsViewerRoots = []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"}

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
			if p := base + `\` + b.relDir + `\` + b.exe; exists(p) {
				return p
			}
		}
	}
	return ""
}

func windowsViewerWindowArgs(url string) []string {
	return []string{"--app=" + withShellParam(url, "windows"), "--window-size=1440,900"}
}

func windowsDashboardWindowArgs(url string) []string {
	return []string{"--app=" + withShellParam(url, "windows"), "--window-size=1280,820", "--no-first-run", "--no-default-browser-check"}
}
