package main

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

func hasUserDataDir(args []string) bool {
	for _, a := range args {
		if strings.HasPrefix(a, "--user-data-dir=") {
			return true
		}
	}
	return false
}

func TestLinuxChromiumSnapAndFlatpakDiscovery(t *testing.T) {
	const target = "http://127.0.0.1:7443"

	t.Run("snap_chromium_omits_user_data_dir", func(t *testing.T) {
		host := linuxBrowserHost{
			lookPath: func(string) (string, error) { return "", errors.New("not found") },
			exists:   func(p string) bool { return p == "/snap/bin/chromium" },
			getenv:   func(string) string { return "" },
		}
		bin, args := resolveDesktopWindowCommandWithHost("linux", target, "", host)
		if bin != "/snap/bin/chromium" {
			t.Fatalf("snap chromium bin = %q, want /snap/bin/chromium", bin)
		}
		if hasUserDataDir(args) {
			t.Fatalf("snap chromium must omit --user-data-dir: %v", args)
		}
		if !slices.Contains(args, "--app="+withShellParam(target, "linux")) {
			t.Fatalf("snap chromium missing --app arg: %v", args)
		}
	})

	t.Run("ubuntu_chromium_browser_snap_wrapper_omits_user_data_dir", func(t *testing.T) {
		host := linuxBrowserHost{
			lookPath: func(name string) (string, error) {
				if name == "chromium-browser" {
					return "/usr/bin/chromium-browser", nil
				}
				return "", errors.New("not found")
			},
			evalSymlinks: func(p string) (string, error) { return p, nil },
			readFile: func(p string) ([]byte, error) {
				if p == "/usr/bin/chromium-browser" {
					return []byte("#!/bin/sh\nexec /snap/bin/chromium \"$@\"\n"), nil
				}
				return nil, os.ErrNotExist
			},
			getenv: func(string) string { return "" },
		}
		bin, args := resolveDesktopWindowCommandWithHost("linux", target, "", host)
		if bin != "/usr/bin/chromium-browser" {
			t.Fatalf("wrapper bin = %q", bin)
		}
		if hasUserDataDir(args) {
			t.Fatalf("ubuntu snap wrapper must omit --user-data-dir: %v", args)
		}
	})

	t.Run("flatpak_chrome_and_brave_honor_default_browser", func(t *testing.T) {
		host := linuxBrowserHost{
			lookPath: func(name string) (string, error) {
				if name == "flatpak" {
					return "/usr/bin/flatpak", nil
				}
				return "", errors.New("not found")
			},
			exists: func(p string) bool {
				return p == "/var/lib/flatpak/exports/bin/com.google.Chrome" ||
					p == "/home/test/.local/share/flatpak/exports/bin/com.brave.Browser"
			},
			homeDir: func() (string, error) { return "/home/test", nil },
			getenv:  func(string) string { return "" },
		}
		bin, args := resolveDesktopWindowCommandWithHost("linux", target, "com.brave.Browser.desktop", host)
		if bin != "/usr/bin/flatpak" || len(args) < 2 || args[0] != "run" || args[1] != "com.brave.Browser" {
			t.Fatalf("flatpak brave = (%q, %v)", bin, args)
		}
		if hasUserDataDir(args) {
			t.Fatalf("flatpak browser must omit --user-data-dir: %v", args)
		}

		vBin, vArgs := resolveViewerWindowCommandWithHost("http://127.0.0.1:7443/?viewer=1", "com.brave.Browser.desktop", host)
		if vBin != "/usr/bin/flatpak" || len(vArgs) < 2 || vArgs[0] != "run" || vArgs[1] != "com.brave.Browser" || hasUserDataDir(vArgs) {
			t.Fatalf("viewer flatpak brave = (%q, %v)", vBin, vArgs)
		}
	})

	t.Run("wayland_ozone_hint_policy", func(t *testing.T) {
		lookChrome := func(name string) (string, error) {
			if name == "google-chrome" {
				return "/usr/bin/google-chrome", nil
			}
			return "", errors.New("not found")
		}
		intelWayland := linuxBrowserHost{
			lookPath: lookChrome,
			exists:   func(string) bool { return false },
			getenv: func(k string) string {
				if k == "WAYLAND_DISPLAY" {
					return "wayland-0"
				}
				if k == "DISPLAY" {
					return ":0"
				}
				return ""
			},
		}
		_, args := resolveDesktopWindowCommandWithHost("linux", target, "", intelWayland)
		if !slices.Contains(args, "--ozone-platform-hint=auto") {
			t.Fatalf("non-NVIDIA Wayland should pass --ozone-platform-hint=auto: %v", args)
		}

		nvidiaXWayland := linuxBrowserHost{
			lookPath: lookChrome,
			exists:   func(p string) bool { return p == "/dev/nvidia0" },
			getenv: func(k string) string {
				if k == "WAYLAND_DISPLAY" {
					return "wayland-0"
				}
				if k == "DISPLAY" {
					return ":0"
				}
				return ""
			},
		}
		_, args = resolveDesktopWindowCommandWithHost("linux", target, "", nvidiaXWayland)
		if slices.Contains(args, "--ozone-platform-hint=auto") {
			t.Fatalf("NVIDIA with XWayland should not force ozone Wayland: %v", args)
		}

		nvidiaPureWayland := linuxBrowserHost{
			lookPath: lookChrome,
			exists:   func(p string) bool { return p == "/dev/nvidia0" },
			getenv: func(k string) string {
				if k == "WAYLAND_DISPLAY" {
					return "wayland-0"
				}
				return ""
			},
		}
		_, args = resolveDesktopWindowCommandWithHost("linux", target, "", nvidiaPureWayland)
		if !slices.Contains(args, "--ozone-platform-hint=auto") {
			t.Fatalf("pure Wayland without DISPLAY must pass --ozone-platform-hint=auto: %v", args)
		}
	})

	t.Run("fallback_browser_chain_without_chromium", func(t *testing.T) {
		bin, args := resolveDesktopWindowCommandForDesktop("linux", target, "firefox.desktop", func(name string) (string, error) {
			if name == "gio" || name == "firefox" {
				return "/usr/bin/" + name, nil
			}
			return "", errors.New("not found")
		})
		if bin != "/usr/bin/gio" || !slices.Equal(args, []string{"open", target}) {
			t.Fatalf("expected gio open fallback, got (%q, %v)", bin, args)
		}

		bin, args = resolveDesktopWindowCommandForDesktop("linux", target, "firefox.desktop", func(name string) (string, error) {
			if name == "firefox" {
				return "/usr/bin/firefox", nil
			}
			return "", errors.New("not found")
		})
		if bin != "/usr/bin/firefox" || !slices.Equal(args, []string{target}) {
			t.Fatalf("expected firefox fallback, got (%q, %v)", bin, args)
		}
	})
}
