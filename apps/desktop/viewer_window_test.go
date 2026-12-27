package main

import (
	"errors"
	"strings"
	"testing"
)

func TestResolveViewerWindowCommandLinux(t *testing.T) {
	const u = "http://127.0.0.1:7443/?viewer=abc"
	bin, args := resolveViewerWindowCommandForDesktop(u, "brave-browser.desktop", func(name string) (string, error) {
		if name == "google-chrome" || name == "brave-browser" {
			return "/usr/bin/" + name, nil
		}
		return "", errors.New("not found")
	})
	if bin != "/usr/bin/brave-browser" {
		t.Fatalf("viewer browser = %q, want the default Chromium browser", bin)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{"--app=" + withShellParam(u, "linux"), "--class=tailconnect-viewer", "--window-size=1440,900"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("viewer args %v missing %q", args, want)
		}
	}
	_, dashArgs := resolveDesktopWindowCommandForDesktop("linux", "http://127.0.0.1:7443", "", func(name string) (string, error) {
		return "/usr/bin/" + name, nil
	})
	profile := func(list []string) string {
		for _, a := range list {
			if strings.HasPrefix(a, "--user-data-dir=") {
				return a
			}
		}
		return ""
	}
	if profile(args) != profile(dashArgs) {
		t.Fatalf("viewer profile %q differs from dashboard profile %q", profile(args), profile(dashArgs))
	}

	if bin, args := resolveViewerWindowCommandForDesktop(u, "", func(name string) (string, error) {
		if name == "xdg-open" || name == "firefox" {
			return "/usr/bin/" + name, nil
		}
		return "", errors.New("not found")
	}); bin != "" || args != nil {
		t.Fatalf("no Chromium browser must be unsupported, got (%q, %v)", bin, args)
	}
}

func TestResolveWindowsViewerBrowser(t *testing.T) {
	env := map[string]string{
		"ProgramFiles":      `C:\Program Files`,
		"ProgramFiles(x86)": `C:\Program Files (x86)`,
		"LocalAppData":      `C:\Users\me\AppData\Local`,
	}
	getenv := func(k string) string { return env[k] }
	existing := map[string]bool{}
	exists := func(p string) bool { return existing[p] }
	noAppPath := func(string) string { return "" }

	if got := resolveWindowsViewerBrowser(getenv, exists, noAppPath); got != "" {
		t.Fatalf("nothing installed = %q, want unsupported", got)
	}

	existing[`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`] = true
	if got := resolveWindowsViewerBrowser(getenv, exists, noAppPath); got != `C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe` {
		t.Fatalf("edge = %q", got)
	}

	existing[`C:\Users\me\AppData\Local\Google\Chrome\Application\chrome.exe`] = true
	if got := resolveWindowsViewerBrowser(getenv, exists, noAppPath); got != `C:\Users\me\AppData\Local\Google\Chrome\Application\chrome.exe` {
		t.Fatalf("per-user chrome = %q, want it preferred over edge", got)
	}

	existing[`D:\Apps\Chrome\chrome.exe`] = true
	appPath := func(exe string) string {
		if exe == "chrome.exe" {
			return `"D:\Apps\Chrome\chrome.exe"`
		}
		return ""
	}
	if got := resolveWindowsViewerBrowser(getenv, exists, appPath); got != `D:\Apps\Chrome\chrome.exe` {
		t.Fatalf("App Paths chrome = %q", got)
	}

	stale := func(string) string { return `E:\gone\brave.exe` }
	delete(existing, `C:\Users\me\AppData\Local\Google\Chrome\Application\chrome.exe`)
	delete(existing, `D:\Apps\Chrome\chrome.exe`)
	if got := resolveWindowsViewerBrowser(getenv, exists, stale); got != `C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe` {
		t.Fatalf("stale App Paths entry = %q, want installed edge", got)
	}

	args := windowsViewerWindowArgs("http://127.0.0.1:7443/?viewer=abc")
	if len(args) == 0 || args[0] != "--app=http://127.0.0.1:7443/?shell=windows&viewer=abc" {
		t.Fatalf("windows viewer args = %v", args)
	}
}

func TestWithShellParam(t *testing.T) {
	for in, want := range map[string]string{
		"http://127.0.0.1:7443":              "http://127.0.0.1:7443/?shell=linux",
		"http://127.0.0.1:7443/":             "http://127.0.0.1:7443/?shell=linux",
		"http://127.0.0.1:7443/?viewer=abc":  "http://127.0.0.1:7443/?shell=linux&viewer=abc",
		"http://127.0.0.1:7443/?shell=mac#x": "http://127.0.0.1:7443/?shell=linux#x",
		"not a url":                          "not a url",
	} {
		if got := withShellParam(in, "linux"); got != want {
			t.Errorf("withShellParam(%q) = %q, want %q", in, got, want)
		}
	}
	dash := windowsDashboardWindowArgs("http://127.0.0.1:7443")
	if len(dash) == 0 || dash[0] != "--app=http://127.0.0.1:7443/?shell=windows" {
		t.Fatalf("windows dashboard args = %v", dash)
	}
}
