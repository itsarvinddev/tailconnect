package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestWindowRequest(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "localhost", "LOCALHOST", "[::1]"} {
		base := "http://" + host + ":7443"
		args := windowArgs(viewerWindow, base+"/?viewer=test#screen")
		want := []string{"--window=viewer", "--window-url=" + base + "/?shell=windows&viewer=test#screen"}
		req, ok := parseWindowRequest(args)
		if !reflect.DeepEqual(args, want) || !ok || req.Kind != viewerWindow || req.Origin != strings.ToLower(base) || req.URL != strings.TrimPrefix(want[1], "--window-url=") {
			t.Errorf("args %v, request %+v, ok %t", args, req, ok)
		}
	}
	for _, raw := range []string{
		"", "file:///tmp/home", "javascript:alert(1)", "https://localhost:80", "http://127.0.0.1",
		"http://localhost:", "http://localhost:0", "http://localhost:65536", "http://localhost:abc",
		"http://127.1:1", "http://127.0.0.2:1", "http://[::ffff:127.0.0.1]:1", "http://[localhost]:1",
		"http://localhost.example:123", "http://example.com@localhost:80", "http://localhost:99@example.com",
		"http://localhost:123\\@example.com", "http://localhost:123/\n", "//localhost:123",
	} {
		if _, ok := parseWindowRequest([]string{"--window=dashboard", "--window-url=" + raw}); ok {
			t.Errorf("accepted %q", raw)
		}
	}
	for _, args := range [][]string{nil, {"--window=viewer"}, windowArgs("bad", "http://localhost:1"), append(windowArgs(viewerWindow, "http://localhost:1"), "--dev-local")} {
		if _, ok := parseWindowRequest(args); ok {
			t.Errorf("accepted args %q", args)
		}
	}
}

func TestWindowRouteAndPermissions(t *testing.T) {
	const origin = "http://localhost:80"
	for _, tt := range []struct {
		target string
		want   windowDestination
	}{
		{"http://localhost/", currentWindow},
		{"http://LOCALHOST:080/path", currentWindow},
		{"http://localhost:81", systemBrowser},
		{"http://127.0.0.1:80", systemBrowser},
		{"https://localhost:80", systemBrowser},
		{"https://example.org", systemBrowser},
		{"file:///test", dropNavigation},
		{"data:text/html,test", dropNavigation},
		{"mailto:test@example.org", dropNavigation},
		{"javascript:alert(1)", dropNavigation},
		{"https://", dropNavigation},
		{"//example.org", dropNavigation},
	} {
		if dest, _ := windowRoute(origin, tt.target, false); dest != tt.want {
			t.Errorf("route %q = %v", tt.target, dest)
		}
		dest, target := windowRoute(origin, tt.target, true)
		if tt.want == currentWindow {
			if _, ok := parseWindowRequest(windowArgs(viewerWindow, target)); dest != newViewer || !ok {
				t.Errorf("popup %q = %v, %q", tt.target, dest, target)
			}
		} else if dest != tt.want {
			t.Errorf("popup %q = %v", tt.target, dest)
		}
		for k := uint32(0); k <= 12; k++ {
			want := tt.want == currentWindow && (k == 1 || k == 2 || k == 4 || k == 6)
			if allowWindowPermission(origin, tt.target, k) != want {
				t.Errorf("permission %d for %q", k, tt.target)
			}
		}
	}
}

func TestLaunchWindowFallback(t *testing.T) {
	const target = "http://127.0.0.1:7443"
	for _, kind := range []windowKind{dashboardWindow, viewerWindow} {
		for _, tt := range []struct{ succeed, calls string }{
			{"host", "H"}, {"app", "HLA"}, {"browser", "HLAB"}, {"none", "HLAB"},
		} {
			var calls string
			ok := launchWindow(kind, target,
				func(args []string) bool {
					calls += "H"
					if !reflect.DeepEqual(args, windowArgs(kind, target)) {
						t.Errorf("host args %v", args)
					}
					return tt.succeed == "host"
				},
				func(args []string) bool {
					calls += "A"
					want := windowsDashboardWindowArgs(target)
					if kind == viewerWindow {
						want = windowsViewerWindowArgs(target)
					}
					if !reflect.DeepEqual(args, want) {
						t.Errorf("app args %v", args)
					}
					return tt.succeed == "app"
				},
				func(raw string) bool { calls += "B"; return tt.succeed == "browser" && raw == target },
				func() { calls += "L" })
			if calls != tt.calls || ok != (tt.succeed != "none") {
				t.Errorf("%s: calls %s, result %v", tt.succeed, calls, ok)
			}
		}
	}
	if launchWindow(viewerWindow, "http://example.org:80", nil, nil, nil, nil) {
		t.Fatal("external viewer")
	}
	if !launchWindow(dashboardWindow, "https://example.org", nil, nil, func(string) bool { return true }, nil) {
		t.Fatal("external link")
	}
}

func TestWindowTheme(t *testing.T) {
	for raw, want := range map[string]windowTheme{
		`{"theme":"dark","color":"#051329"}`:  {true, 0x051329},
		`{"theme":"light","color":"#eAf1Ff"}`: {false, 0xeaf1ff},
		`{"theme":"light"}`:                   {false, 0xf5f8ff},
		`{"theme":"dark","color":""}`:         {true, 0x081831},
	} {
		if got, ok := parseWindowTheme(raw); !ok || got != want {
			t.Errorf("%s = %+v, %t", raw, got, ok)
		}
	}
	if initialTheme(true).colorRef() != 0x311808 {
		t.Fatal("COLORREF byte order")
	}
	for _, raw := range []string{"", "{}", `{"theme":"system"}`, `{"theme":"dark","color":"#123"}`, `{"theme":"light","color":"#gg0000"}`, strings.Repeat(" ", 300) + `{"theme":"dark"}`} {
		if _, ok := parseWindowTheme(raw); ok {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestCompactWindowSizing(t *testing.T) {
	if w, h := minimumSize(viewerWindow, 144); w != 570 || h != 390 {
		t.Fatalf("session at 150%% = %dx%d", w, h)
	}
	if w, h := minimumSize(dashboardWindow, 192); w != 960 || h != 720 {
		t.Fatalf("dashboard at 200%% = %dx%d", w, h)
	}
}

func TestWindowPlacement(t *testing.T) {
	work := windowRect{-1920, 40, 0, 1080}
	for _, tt := range []struct {
		kind        windowKind
		saved, want windowState
	}{
		{dashboardWindow, windowState{}, windowState{-1600, 150, 1280, 820, 96, false}},
		{viewerWindow, windowState{}, windowState{-1680, 110, 1440, 900, 96, false}},
		{viewerWindow, windowState{5000, -700, 1, 1, 96, true}, windowState{-380, 40, 380, 260, 96, true}},
		{viewerWindow, windowState{-1600, 200, 2000, 1400, 192, false}, windowState{-1600, 200, 1000, 700, 96, false}},
		{dashboardWindow, windowState{-3000, 800, 3000, 3000, 96, false}, windowState{-1920, 40, 1920, 1040, 96, false}},
	} {
		if got := placeWindow(tt.kind, tt.saved, work, 96); got != tt.want {
			t.Errorf("got %+v, want %+v", got, tt.want)
		}
	}
	if got := placeWindow(dashboardWindow, windowState{}, windowRect{0, 0, 800, 500}, 144); got.Width != 800 || got.Height != 500 {
		t.Errorf("small screen %+v", got)
	}
	if got := placeWindow(viewerWindow, windowState{}, windowRect{0, 0, 3840, 2160}, 144); got.Width != 2160 || got.Height != 1350 {
		t.Errorf("high DPI %+v", got)
	}
}

func TestWindowStatePersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "window-state.json")
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	want := map[windowKind]windowState{dashboardWindow: {-300, 0, 1200, 700, 96, true}, viewerWindow: {200, 120, 1500, 1000, 144, false}}
	for kind, s := range want {
		if err := saveWindowState(path, kind, s); err != nil {
			t.Fatal(err)
		}
	}
	if got := loadWindowStates(path); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
}

func TestParseWindowCommand(t *testing.T) {
	for raw, want := range map[string]windowCommand{
		`{"tailconnectWindow":"focus"}`:       windowCommandFocus,
		`{"tailconnectWindow":"yield"}`:       windowCommandYield,
		`{"tailconnectWindow":"close"}`:       windowCommandNone,
		`{"theme":"dark","color":"#000"}`:     windowCommandNone,
		`"{\"tailconnectWindow\":\"focus\"}"`: windowCommandNone,
		`not json`:                            windowCommandNone,
		`{"tailconnectWindow":"focus","x":"` + strings.Repeat("a", 200) + `"}`: windowCommandNone,
	} {
		if got := parseWindowCommand(raw); got != want {
			t.Errorf("parseWindowCommand(%s) = %q, want %q", raw, got, want)
		}
	}
}

func TestParseWindowChildArgsNeverFallsThroughOnMalformedWindowFlags(t *testing.T) {
	for _, nonChild := range [][]string{nil, {"--dev-local"}, {"--addr", "127.0.0.1:7443"}} {
		if _, isChild, err := parseWindowChildArgs(nonChild); isChild || err != nil {
			t.Errorf("non-child args %v = (isChild=%v, err=%v)", nonChild, isChild, err)
		}
	}
	for _, valid := range [][]string{
		windowArgs(dashboardWindow, "http://127.0.0.1:7443"),
		windowArgs(viewerWindow, "http://localhost:7443/?viewer=1"),
	} {
		if _, isChild, err := parseWindowChildArgs(valid); !isChild || err != nil {
			t.Errorf("valid child args %v = (isChild=%v, err=%v)", valid, isChild, err)
		}
	}
	for _, malformed := range [][]string{
		{"--window"},
		{"--window=bad"},
		{"--window=viewer"},
		{"--window=viewer", "--window-url=https://example.org"},
		{"--window-url=http://127.0.0.1:7443"},
		append(windowArgs(dashboardWindow, "http://127.0.0.1:7443"), "--dev-local"),
	} {
		if _, isChild, err := parseWindowChildArgs(malformed); !isChild || err == nil {
			t.Errorf("malformed child args %v = (isChild=%v, err=%v), want handled error", malformed, isChild, err)
		}
	}
}
