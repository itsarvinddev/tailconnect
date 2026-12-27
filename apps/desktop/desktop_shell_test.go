package main

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestAppWindowProfileStaysInsideTheDataDir(t *testing.T) {
	config := func() (string, error) { return "/home/u/.config", nil }
	if got, want := appWindowProfilePath("/data/tc", config), filepath.Join("/data/tc", "app-window"); got != want {
		t.Fatalf("profile with a data dir override = %q, want %q", got, want)
	}
	if got, want := appWindowProfilePath("", config), filepath.Join("/home/u/.config", "tailconnect", "app-window"); got != want {
		t.Fatalf("default profile = %q, want %q", got, want)
	}
	if got := appWindowProfilePath("", func() (string, error) { return "", errors.New("no home") }); got != "" {
		t.Fatalf("profile without a config dir = %q, want none", got)
	}

	dir := t.TempDir()
	t.Setenv("TAILCONNECT_DATA_DIR", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "must-stay-empty"))
	if got, want := appWindowProfileDir(), filepath.Join(dir, "app-window"); got != want {
		t.Fatalf("appWindowProfileDir = %q, want %q", got, want)
	}
}

func TestLinuxShellNameDescribesTheWindow(t *testing.T) {
	for _, tc := range []struct {
		headless bool
		command  string
		want     string
	}{
		{false, "/usr/bin/google-chrome-stable", "chromium-app-window"},
		{false, "/usr/bin/flatpak", "chromium-app-window"},
		{false, "/usr/bin/xdg-open", "browser-fallback"},
		{false, "/usr/bin/firefox", "browser-fallback"},
		{false, "", "no-browser"},
		{true, "/usr/bin/google-chrome-stable", "headless"},
	} {
		if got := linuxShellName(tc.headless, tc.command); got != tc.want {
			t.Errorf("linuxShellName(%v, %q) = %q, want %q", tc.headless, tc.command, got, tc.want)
		}
	}
}

func TestOnlyTheAppWindowBrowserIsClosed(t *testing.T) {
	profile := "/data/tc/app-window"
	for _, tc := range []struct {
		name    string
		cmdline string
		want    bool
	}{
		{"app window browser as Chromium retitles it", "/opt/google/chrome/chrome --app=http://127.0.0.1:1/ --user-data-dir=" + profile + "\x00", true},
		{"app window browser with NUL separators", "/usr/bin/chromium\x00--user-data-dir=" + profile + "\x00--app=http://127.0.0.1:1/\x00", true},
		{"its renderer", "/opt/google/chrome/chrome --type=renderer --user-data-dir=" + profile, false},
		{"the person's own browser", "/opt/google/chrome/chrome --ozone-platform=wayland", false},
		{"another data dir", "/opt/google/chrome/chrome --user-data-dir=/data/other/app-window", false},
		{"a longer path", "/opt/google/chrome/chrome --user-data-dir=" + profile + "-2", false},
	} {
		if got := isAppWindowBrowserProcess(tc.cmdline, profile); got != tc.want {
			t.Errorf("%s: closed = %v, want %v", tc.name, got, tc.want)
		}
	}
	if isAppWindowBrowserProcess("chrome --user-data-dir=", "") {
		t.Fatal("a browser without a dedicated profile must never be closed")
	}
}

func TestVersionWordPrintsTheVersionInsteadOfStartingTheApp(t *testing.T) {
	if !asksForVersion([]string{"version"}) {
		t.Fatal("the version word was not recognised")
	}
	for _, args := range [][]string{nil, {"--headless"}, {"version", "--headless"}, {"--hostname", "version"}} {
		if asksForVersion(args) {
			t.Fatalf("%v was treated as a version request", args)
		}
	}
}
