package main

import (
	"encoding/json"
	"net"
	"net/url"
	"strconv"
	"strings"
)

type windowKind string

const (
	dashboardWindow windowKind = "dashboard"
	viewerWindow    windowKind = "viewer"
)

type windowRequest struct {
	Kind   windowKind
	URL    string
	Origin string
}

// Require a literal loopback authority and an explicit TCP port at startup.
// Never resolve a supplied hostname or accept URL credentials.
func parseWindowRequest(args []string) (windowRequest, bool) {
	if len(args) != 2 {
		return windowRequest{}, false
	}
	name, ok := strings.CutPrefix(args[0], "--window=")
	kind := windowKind(name)
	if !ok || (kind != dashboardWindow && kind != viewerWindow) {
		return windowRequest{}, false
	}
	raw, ok := strings.CutPrefix(args[1], "--window-url=")
	u := windowHTTPURL(raw)
	if !ok || u == nil || u.Scheme != "http" || u.Port() == "" {
		return windowRequest{}, false
	}
	switch strings.ToLower(u.Hostname()) {
	case "127.0.0.1", "localhost", "::1":
	default:
		return windowRequest{}, false
	}
	if !strings.EqualFold(u.Host, net.JoinHostPort(u.Hostname(), u.Port())) {
		return windowRequest{}, false
	}
	return windowRequest{kind, withShellParam(raw, "windows"), windowOrigin(u)}, true
}

func windowHTTPURL(raw string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || strings.Contains(raw, `\`) {
		return nil
	}
	if u.Port() != "" {
		if p, err := strconv.ParseUint(u.Port(), 10, 16); err != nil || p == 0 {
			return nil
		}
	}
	return u
}

func windowOrigin(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	return u.Scheme + "://" + net.JoinHostPort(strings.ToLower(u.Hostname()), strings.TrimLeft(port, "0"))
}

type windowDestination int

const (
	dropNavigation windowDestination = iota
	currentWindow
	newViewer
	systemBrowser
)

// WebView2 canonicalizes the default HTTP port away. Put it back for
// same-origin popups, whose children enforce the startup rule again.
func windowRoute(origin, target string, popup bool) (windowDestination, string) {
	u := windowHTTPURL(target)
	if u == nil {
		return dropNavigation, ""
	}
	if windowOrigin(u) != origin {
		return systemBrowser, target
	}
	if !popup {
		return currentWindow, target
	}
	if u.Port() == "" {
		u.Host = net.JoinHostPort(u.Hostname(), "80")
	}
	return newViewer, u.String()
}

func sameWindowOrigin(origin, target string) bool {
	where, _ := windowRoute(origin, target, false)
	return where == currentWindow
}

// COREWEBVIEW2_PERMISSION_KIND constants from WebView2.h.
const (
	permissionMicrophone    = 1
	permissionCamera        = 2
	permissionNotifications = 4
	permissionClipboardRead = 6
)

func allowWindowPermission(origin, source string, kind uint32) bool {
	switch kind {
	case permissionMicrophone, permissionCamera, permissionNotifications, permissionClipboardRead:
		return sameWindowOrigin(origin, source)
	}
	return false
}

func windowArgs(kind windowKind, target string) []string {
	return []string{"--window=" + string(kind), "--window-url=" + withShellParam(target, "windows")}
}

func launchWindow(kind windowKind, target string, host, chromium func([]string) bool, browser func(string) bool, fallback func()) bool {
	args := windowArgs(kind, target)
	if _, valid := parseWindowRequest(args); !valid {
		// The launcher also opens non-dashboard links for the tunnel CLI.
		return kind == dashboardWindow && windowHTTPURL(target) != nil && browser(target)
	}
	if host(args) {
		return true
	}
	fallback()
	var appArgs []string
	if kind == viewerWindow {
		appArgs = windowsViewerWindowArgs(target)
	} else {
		appArgs = windowsDashboardWindowArgs(target)
	}
	return chromium(appArgs) || browser(target)
}

type windowTheme struct {
	Dark bool
	RGB  uint32
}

func initialTheme(dark bool) windowTheme {
	if dark {
		return windowTheme{true, 0x081831}
	}
	return windowTheme{false, 0xF5F8FF}
}

func parseWindowTheme(raw string) (windowTheme, bool) {
	var msg struct{ Theme, Color string }
	if len(raw) > 256 || json.Unmarshal([]byte(raw), &msg) != nil || (msg.Theme != "dark" && msg.Theme != "light") {
		return windowTheme{}, false
	}
	theme := initialTheme(msg.Theme == "dark")
	if msg.Color != "" {
		if len(msg.Color) != 7 || msg.Color[0] != '#' {
			return windowTheme{}, false
		}
		rgb, err := strconv.ParseUint(msg.Color[1:], 16, 24)
		if err != nil {
			return windowTheme{}, false
		}
		theme.RGB = uint32(rgb)
	}
	return theme, true
}

// Win32 COLORREF is 0x00BBGGRR.
func (theme windowTheme) colorRef() uint32 {
	return theme.RGB>>16 | theme.RGB&0x00ff00 | (theme.RGB&0xff)<<16
}

type windowCommand string

const (
	windowCommandNone  windowCommand = ""
	windowCommandFocus windowCommand = "focus"
	windowCommandYield windowCommand = "yield"
)

// parseWindowCommand reads a window request posted by the page, such as
// {"tailassistWindow":"focus"}. Anything else is not a window command.
func parseWindowCommand(raw string) windowCommand {
	var msg struct {
		Command string `json:"tailassistWindow"`
	}
	if len(raw) > 128 || json.Unmarshal([]byte(raw), &msg) != nil {
		return windowCommandNone
	}
	switch windowCommand(msg.Command) {
	case windowCommandFocus:
		return windowCommandFocus
	case windowCommandYield:
		return windowCommandYield
	}
	return windowCommandNone
}
