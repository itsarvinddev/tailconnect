//go:build linux

package display

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const xrandrFixture = `Screen 0: minimum 320 x 200, current 3840 x 1080, maximum 16384 x 16384
DP-1 connected primary 1920x1080+0+0 (normal left inverted right x axis y axis) 500mm x 280mm
   1920x1080     60.00*+  59.94  120.00
   1280x720      60.00
   1920x1080_custom 60.00
HDMI-1 disconnected (normal left inverted right x axis y axis)
DP-2 connected 1920x1080+1920+0 (normal left inverted right x axis y axis)
   1920x1080     60.00*+ NaN Inf 1000.00
`

func TestXrandrParsesOnlyConnectedAdvertisedModes(t *testing.T) {
	ds := parseXrandr(xrandrFixture)
	if len(ds) != 2 {
		t.Fatalf("displays: %+v", ds)
	}
	if ds[0].ID != "DP-1" || ds[1].ID != "DP-2" {
		t.Fatalf("unexpected IDs: %+v", ds)
	}
	if ds[0].Current != (Mode{1920, 1080, 1, 60}) {
		t.Fatalf("current: %+v", ds[0].Current)
	}
	if len(ds[0].Modes) != 4 {
		t.Fatalf("modes: %+v", ds[0].Modes)
	}
	if len(ds[1].Modes) != 1 {
		t.Fatalf("invalid rates accepted: %+v", ds[1].Modes)
	}
}
func TestXrandrUnknownOutputAndModesNeverChangeDisplay(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "xrandr")
	logPath := filepath.Join(dir, "mutations")
	t.Setenv("TAILCONNECT_TEST_DISPLAY_LOG", logPath)
	script := "#!/bin/sh\nif [ \"$1\" = \"--query\" ]; then\ncat <<'DISPLAY_FIXTURE'\n" + xrandrFixture + "DISPLAY_FIXTURE\nelse\nprintf '%s\\n' \"$@\" >> \"$TAILCONNECT_TEST_DISPLAY_LOG\"\nfi\n"
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	b := &xrandrBackend{path: path}
	ctx := context.Background()
	for _, req := range []struct {
		id   string
		mode Mode
	}{{"DP-3", Mode{1920, 1080, 1, 60}}, {"DP-1;touch nope", Mode{1920, 1080, 1, 60}}, {"DP-1", Mode{3840, 2160, 1, 60}}, {"DP-1", Mode{1920, 1080, 2, 60}}} {
		if err := b.setMode(ctx, req.id, req.mode); !errors.Is(err, ErrNotFound) {
			t.Fatalf("set %+v: %v", req, err)
		}
	}
	if _, err := os.Stat(logPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected mutation: %v", err)
	}
	if err := b.setMode(ctx, "DP-1", Mode{1920, 1080, 1, 120}); err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(log) != "--output\nDP-1\n--mode\n1920x1080\n--rate\n120.00\n" {
		t.Fatalf("mutation arguments: %q", log)
	}
}
func TestWaylandNeverChangesXwaylandDisplay(t *testing.T) {
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	t.Setenv("DISPLAY", ":0")
	t.Setenv("XDG_CURRENT_DESKTOP", "KDE")
	t.Setenv("HYPRLAND_INSTANCE_SIGNATURE", "")
	t.Setenv("SWAYSOCK", "")
	b := newBackend()
	s, err := b.status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.CanCreate || s.CanSetMode || !strings.Contains(s.Hint, "compositor") {
		t.Fatalf("misleading capabilities: %+v", s)
	}
	if err := b.setMode(context.Background(), "DP-1", Mode{1920, 1080, 1, 60}); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
}
