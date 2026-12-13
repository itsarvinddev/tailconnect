//go:build linux

package display

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func envOf(vars map[string]string) func(string) string {
	return func(k string) string { return vars[k] }
}

func TestDetectDesktop(t *testing.T) {
	for _, tc := range []struct {
		env  map[string]string
		kind desktopKind
		name string
	}{
		{map[string]string{"HYPRLAND_INSTANCE_SIGNATURE": "abc", "WAYLAND_DISPLAY": "wayland-1", "XDG_CURRENT_DESKTOP": "Hyprland"}, desktopHyprland, "Hyprland"},
		{map[string]string{"SWAYSOCK": "/run/user/1000/sway-ipc.sock"}, desktopSway, "Sway"},
		{map[string]string{"WAYLAND_DISPLAY": "wayland-0", "XDG_CURRENT_DESKTOP": "ubuntu:GNOME"}, desktopGNOME, "GNOME"},
		{map[string]string{"WAYLAND_DISPLAY": "wayland-0", "XDG_CURRENT_DESKTOP": "KDE", "DISPLAY": ":0"}, desktopOtherWayland, "KDE"},
		{map[string]string{"WAYLAND_DISPLAY": "wayland-0"}, desktopOtherWayland, "this Wayland desktop"},
		{map[string]string{"DISPLAY": ":0", "XDG_CURRENT_DESKTOP": "GNOME"}, desktopX11, "X11"},
		{map[string]string{"HYPRLAND_INSTANCE_SIGNATURE": "  "}, desktopHeadless, "a headless session"},
	} {
		got := detectDesktop(envOf(tc.env))
		if got.kind != tc.kind || got.name != tc.name {
			t.Errorf("%v: got %+v", tc.env, got)
		}
	}
}

func TestValidOutputName(t *testing.T) {
	for _, ok := range []string{"TAILASSIST-1", "HEADLESS-12", "a"} {
		if err := validOutputName(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "HEADLESS 1", "x;rm", "--help!", strings.Repeat("a", 33), "DP-1,1920x1080"} {
		if err := validOutputName(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestCommandRunnerAppliesTimeoutAndCapsOutput(t *testing.T) {
	var deadline time.Time
	r := commandRunner(func(ctx context.Context, name string, args ...string) ([]byte, error) {
		deadline, _ = ctx.Deadline()
		return nil, nil
	})
	if _, err := r.run(context.Background(), "true"); err != nil {
		t.Fatal(err)
	}
	if left := time.Until(deadline); left <= 0 || left > commandTimeout {
		t.Fatalf("deadline %v", left)
	}
	b := &cappedBuffer{limit: 4}
	if n, err := b.Write([]byte("abcdef")); n != 6 || err != nil || b.String() != "abcd" || !b.truncated {
		t.Fatalf("capped: %d %v %q %v", n, err, b.String(), b.truncated)
	}
}

// fakeCompositor answers hyprctl and swaymsg like a compositor with headless
// outputs, recording every command line.
type fakeCompositor struct {
	t        *testing.T
	calls    []string
	outputs  []outputInfo
	nextSway int
	ignore   bool // ignore mode changes, as a compositor rejecting the mode
	failOn   string
}

func (f *fakeCompositor) runner() commandRunner {
	return func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if _, ok := ctx.Deadline(); !ok {
			f.t.Fatalf("%s ran without a deadline", name)
		}
		line := strings.Join(append([]string{name}, args...), " ")
		f.calls = append(f.calls, line)
		if f.failOn != "" && strings.HasPrefix(line, f.failOn) {
			return nil, errors.New("refused")
		}
		switch {
		case line == "hyprctl -j monitors all":
			return f.hyprJSON(), nil
		case line == "swaymsg -t get_outputs -r":
			return f.swayJSON(), nil
		case len(args) == 4 && name == "hyprctl" && args[0] == "output" && args[1] == "create":
			f.outputs = append(f.outputs, outputInfo{name: args[3], width: 1920, height: 1080, scale: 1, refreshHz: 60})
		case name == "swaymsg" && line == "swaymsg create_output":
			f.nextSway++
			f.outputs = append(f.outputs, outputInfo{name: "HEADLESS-" + strconv.Itoa(f.nextSway), width: 1920, height: 1080, scale: 1, refreshHz: 60})
		case name == "hyprctl" && args[0] == "keyword":
			parts := strings.Split(args[2], ",")
			f.applyMode(parts[0], parts[1], parts[3])
		case name == "swaymsg" && len(args) == 6 && args[2] == "mode":
			f.applyMode(args[1], strings.TrimSuffix(args[3], "Hz"), args[5])
		case name == "hyprctl" && args[0] == "output" && args[1] == "remove", name == "swaymsg" && len(args) == 3 && args[2] == "unplug":
			target := args[2]
			if name == "swaymsg" {
				target = args[1]
			}
			f.outputs = slices.DeleteFunc(f.outputs, func(o outputInfo) bool { return o.name == target })
		default:
			f.t.Fatalf("unexpected command %q", line)
		}
		return []byte("ok"), nil
	}
}

func (f *fakeCompositor) applyMode(name, mode, scale string) {
	if f.ignore {
		return
	}
	var w, h int
	var hz float64
	if _, err := fmt.Sscanf(mode, "%dx%d@%g", &w, &h, &hz); err != nil {
		f.t.Fatalf("mode %q: %v", mode, err)
	}
	s, _ := strconv.ParseFloat(scale, 64)
	for i := range f.outputs {
		if f.outputs[i].name == name {
			f.outputs[i] = outputInfo{name: name, width: w, height: h, scale: s, refreshHz: hz}
		}
	}
}

func (f *fakeCompositor) hyprJSON() []byte {
	list := []map[string]any{}
	for _, o := range f.outputs {
		list = append(list, map[string]any{"id": len(list), "name": o.name, "description": o.description, "width": o.width, "height": o.height, "refreshRate": o.refreshHz - 0.0004, "scale": o.scale, "disabled": false})
	}
	data, _ := json.Marshal(list)
	return data
}

func (f *fakeCompositor) swayJSON() []byte {
	list := []map[string]any{}
	for _, o := range f.outputs {
		list = append(list, map[string]any{"name": o.name, "make": "Unknown", "model": "Unknown", "active": true, "scale": o.scale,
			"current_mode": map[string]any{"width": o.width, "height": o.height, "refresh": int(o.refreshHz * 1000)}})
	}
	data, _ := json.Marshal(list)
	return data
}

const hyprMonitorsFixture = `[{"id":0,"name":"eDP-1","description":"BOE 0x0BCA","make":"BOE","model":"0x0BCA","width":2256,"height":1504,"refreshRate":59.99900,"x":0,"y":0,"scale":1.50,"disabled":false,"availableModes":["2256x1504@60.00Hz"]},
{"id":1,"name":"TAILASSIST-1","description":"Headless","width":3840,"height":2160,"refreshRate":59.99600,"x":1504,"y":0,"scale":2.00,"disabled":false,"availableModes":[]}]`

const swayOutputsFixture = `[{"id":3,"type":"output","name":"DP-1","make":"Dell Inc.","model":"U2720Q","active":true,"scale":1.0,"current_mode":{"width":3840,"height":2160,"refresh":59997},"modes":[{"width":3840,"height":2160,"refresh":59997}]},
{"id":7,"type":"output","name":"HEADLESS-1","make":"headless","model":"headless","active":true,"scale":2.0,"current_mode":{"width":2560,"height":1440,"refresh":120000},"modes":[]}]`

func TestParseCompositorOutputLists(t *testing.T) {
	hypr, err := parseHyprMonitors([]byte(hyprMonitorsFixture))
	if err != nil || len(hypr) != 2 {
		t.Fatalf("hypr: %+v %v", hypr, err)
	}
	if got := hypr[1].mode(); got.Width != 1920 || got.Height != 1080 || got.Scale != 2 || !hypr[1].matches(Mode{1920, 1080, 2, 60}) {
		t.Fatalf("hypr mode: %+v", got)
	}
	sway, err := parseSwayOutputs([]byte(swayOutputsFixture))
	if err != nil || len(sway) != 2 {
		t.Fatalf("sway: %+v %v", sway, err)
	}
	if sway[0].description != "Dell Inc. U2720Q" || !sway[1].matches(Mode{1280, 720, 2, 120}) {
		t.Fatalf("sway: %+v", sway)
	}
	if _, err := parseHyprMonitors([]byte("not json")); err == nil {
		t.Fatal("garbage accepted")
	}
}

func hyprBackend(f *fakeCompositor) *linuxBackend {
	return newLinuxBackend(envOf(map[string]string{"HYPRLAND_INSTANCE_SIGNATURE": "sig", "WAYLAND_DISPLAY": "wayland-1"}), f.runner(), nil, &virtualRegistry{})
}

func swayBackend(f *fakeCompositor) *linuxBackend {
	return newLinuxBackend(envOf(map[string]string{"SWAYSOCK": "/tmp/sway.sock", "WAYLAND_DISPLAY": "wayland-1"}), f.runner(), nil, &virtualRegistry{})
}

func TestHyprlandCreateSetModeRemoveSequence(t *testing.T) {
	f := &fakeCompositor{t: t, outputs: []outputInfo{{name: "eDP-1", width: 2256, height: 1504, scale: 1.5, refreshHz: 60}, {name: "TAILASSIST-1", width: 800, height: 600, scale: 1, refreshHz: 60}}}
	b := hyprBackend(f)
	ctx := context.Background()
	d, err := b.create(ctx, Mode{1920, 1080, 2, 60})
	if err != nil {
		t.Fatal(err)
	}
	if d.ID != "TAILASSIST-2" || !d.Virtual {
		t.Fatalf("display: %+v", d)
	}
	want := []string{
		"hyprctl -j monitors all",
		"hyprctl output create headless TAILASSIST-2",
		"hyprctl keyword monitor TAILASSIST-2,3840x2160@60,auto,2",
		"hyprctl -j monitors all",
	}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("calls:\n%s", strings.Join(f.calls, "\n"))
	}
	s, err := b.status(ctx)
	if err != nil || s.Backend != "hyprland" || !s.CanCreate || !s.CanSetMode || len(s.Displays) != 3 {
		t.Fatalf("status: %+v %v", s, err)
	}
	if s.Displays[1].Virtual || !s.Displays[2].Virtual || s.Displays[2].Current != (Mode{1920, 1080, 2, 59.9996}) {
		t.Fatalf("virtual flags: %+v", s.Displays)
	}

	// Only outputs this engine created are virtual, even with our name prefix.
	f.calls = nil
	for _, id := range []string{"TAILASSIST-1", "eDP-1"} {
		if err := b.remove(ctx, id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("remove %s: %v", id, err)
		}
		if err := b.setMode(ctx, id, Mode{1280, 720, 1, 60}); !errors.Is(err, ErrNotFound) {
			t.Fatalf("mode %s: %v", id, err)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("foreign output touched: %v", f.calls)
	}

	if err := b.setMode(ctx, "TAILASSIST-2", Mode{1280, 720, 1, 120}); err != nil {
		t.Fatal(err)
	}
	if err := b.remove(ctx, "TAILASSIST-2"); err != nil {
		t.Fatal(err)
	}
	want = []string{
		"hyprctl keyword monitor TAILASSIST-2,1280x720@120,auto,1",
		"hyprctl -j monitors all",
		"hyprctl output remove TAILASSIST-2",
	}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("calls:\n%s", strings.Join(f.calls, "\n"))
	}
	if len(b.ownedVirtualIDs()) != 0 {
		t.Fatal("removed output still owned")
	}
}

func TestHyprlandRollsBackWhenModeDoesNotTakeEffect(t *testing.T) {
	f := &fakeCompositor{t: t, ignore: true}
	b := hyprBackend(f)
	_, err := b.create(context.Background(), Mode{2560, 1440, 1, 120})
	if err == nil || !strings.Contains(err.Error(), "did not apply 2560x1440") {
		t.Fatalf("err: %v", err)
	}
	if len(f.outputs) != 0 || len(b.ownedVirtualIDs()) != 0 {
		t.Fatalf("output left behind: %+v", f.outputs)
	}
	if last := f.calls[len(f.calls)-1]; last != "hyprctl output remove TAILASSIST-1" {
		t.Fatalf("no roll-back: %v", f.calls)
	}
}

func TestHyprlandRollsBackWhenModeCommandFails(t *testing.T) {
	f := &fakeCompositor{t: t, failOn: "hyprctl keyword"}
	b := hyprBackend(f)
	if _, err := b.create(context.Background(), Mode{1920, 1080, 1, 60}); err == nil {
		t.Fatal("expected failure")
	}
	if len(f.outputs) != 0 {
		t.Fatalf("output left behind: %+v", f.outputs)
	}
}

func TestSwayCreateFindsNewOutputByDiff(t *testing.T) {
	f := &fakeCompositor{t: t, nextSway: 1, outputs: []outputInfo{{name: "DP-1", width: 3840, height: 2160, scale: 1, refreshHz: 60}, {name: "HEADLESS-1", width: 1024, height: 768, scale: 1, refreshHz: 60}}}
	b := swayBackend(f)
	ctx := context.Background()
	d, err := b.create(ctx, Mode{1280, 720, 2, 59.94})
	if err != nil {
		t.Fatal(err)
	}
	if d.ID != "HEADLESS-2" {
		t.Fatalf("display: %+v", d)
	}
	want := []string{
		"swaymsg -t get_outputs -r",
		"swaymsg create_output",
		"swaymsg -t get_outputs -r",
		"swaymsg output HEADLESS-2 mode 2560x1440@59.94Hz scale 2",
		"swaymsg -t get_outputs -r",
	}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("calls:\n%s", strings.Join(f.calls, "\n"))
	}
	f.calls = nil
	if err := b.remove(ctx, "HEADLESS-1"); !errors.Is(err, ErrNotFound) || len(f.calls) != 0 {
		t.Fatalf("pre-existing headless output removed: %v %v", err, f.calls)
	}
	if err := b.setMode(ctx, "DP-1", Mode{1920, 1080, 1, 60}); !errors.Is(err, ErrNotFound) || len(f.calls) != 0 {
		t.Fatalf("real output changed: %v %v", err, f.calls)
	}
	if err := b.close(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.calls, []string{"swaymsg output HEADLESS-2 unplug"}) {
		t.Fatalf("close: %v", f.calls)
	}
}

func TestSwayRollsBackWhenModeDoesNotTakeEffect(t *testing.T) {
	f := &fakeCompositor{t: t, ignore: true}
	b := swayBackend(f)
	if _, err := b.create(context.Background(), Mode{1920, 1080, 1, 144}); err == nil {
		t.Fatal("expected verify failure")
	}
	if len(f.outputs) != 0 || f.calls[len(f.calls)-1] != "swaymsg output HEADLESS-1 unplug" {
		t.Fatalf("no roll-back: %v %+v", f.calls, f.outputs)
	}
}

func TestVirtualDisplayLimitIsFour(t *testing.T) {
	f := &fakeCompositor{t: t}
	b := swayBackend(f)
	for i := 0; i < 4; i++ {
		if _, err := b.create(context.Background(), Mode{1280, 720, 1, 60}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := b.create(context.Background(), Mode{1280, 720, 1, 60}); err == nil || !strings.Contains(err.Error(), "four") {
		t.Fatalf("fifth display: %v", err)
	}
}

func gnomeBackendFor(reg *virtualRegistry) *linuxBackend {
	return newLinuxBackend(envOf(map[string]string{"WAYLAND_DISPLAY": "wayland-0", "XDG_CURRENT_DESKTOP": "GNOME"}), func(context.Context, string, ...string) ([]byte, error) {
		return nil, errors.New("GNOME must not run commands")
	}, nil, reg)
}

func TestGNOMEPendingVirtualDisplayLifecycle(t *testing.T) {
	reg := &virtualRegistry{}
	b := gnomeBackendFor(reg)
	ctx := context.Background()
	if _, err := b.create(ctx, Mode{1920, 1080, 2, 60}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "scale") {
		t.Fatalf("HiDPI: %v", err)
	}
	d, err := b.create(ctx, Mode{2560, 1440, 1, 120})
	if err != nil {
		t.Fatal(err)
	}
	if d.ID != "gnome-virtual-1" || d.State != StateActiveWhenShared || !d.Virtual || d.Current != (Mode{2560, 1440, 1, 120}) {
		t.Fatalf("display: %+v", d)
	}
	s, err := b.status(ctx)
	if err != nil || s.Backend != "gnome" || !s.CanCreate || s.CanSetMode || len(s.Displays) != 1 || !strings.Contains(s.Hint, "shared") {
		t.Fatalf("status: %+v", s)
	}
	if m, ok := reg.lookup("gnome-virtual-1"); !ok || m.Width != 2560 {
		t.Fatalf("lookup: %+v %v", m, ok)
	}
	for _, id := range []string{"gnome-virtual-2", "gnome-virtual-01", "gnome-virtual-x", "DP-1"} {
		if _, ok := reg.lookup(id); ok {
			t.Fatalf("lookup %q matched", id)
		}
	}
	if err := b.setMode(ctx, "gnome-virtual-1", Mode{1920, 1080, 2, 60}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("HiDPI mode: %v", err)
	}
	if err := b.setMode(ctx, "gnome-virtual-1", Mode{1920, 1080, 1, 60}); err != nil {
		t.Fatal(err)
	}
	if err := b.remove(ctx, "gnome-virtual-1"); err != nil {
		t.Fatal(err)
	}
	if err := b.remove(ctx, "gnome-virtual-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second remove: %v", err)
	}
	for i := 1; i <= 4; i++ {
		if d, err := b.create(ctx, Mode{1280, 720, 1, 60}); err != nil || d.ID != "gnome-virtual-"+strconv.Itoa(i) {
			t.Fatalf("create %d: %+v %v", i, d, err)
		}
	}
	if _, err := b.create(ctx, Mode{1280, 720, 1, 60}); err == nil {
		t.Fatal("fifth GNOME display accepted")
	}
}

func TestUnsupportedDesktopsNameTheDesktop(t *testing.T) {
	for env, name := range map[string]string{"KDE": "KDE", "": "this Wayland desktop"} {
		b := newLinuxBackend(envOf(map[string]string{"WAYLAND_DISPLAY": "wayland-0", "XDG_CURRENT_DESKTOP": env}), nil, nil, &virtualRegistry{})
		_, err := b.create(context.Background(), Mode{1920, 1080, 1, 60})
		if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), name) {
			t.Fatalf("%q: %v", env, err)
		}
		s, _ := b.status(context.Background())
		if s.CanCreate || s.CanSetMode || !strings.Contains(s.Hint, name) {
			t.Fatalf("%q status: %+v", env, s)
		}
		if b.canRestoreVirtual() {
			t.Fatal("restore enabled on unsupported desktop")
		}
	}
	x11 := newLinuxBackend(envOf(map[string]string{"DISPLAY": ":0"}), nil, func(string) (string, error) { return "/usr/bin/xrandr", nil }, &virtualRegistry{})
	if active, _ := x11.active(); active.(*xrandrBackend).path != "/usr/bin/xrandr" {
		t.Fatal("X11 lost xrandr mode switching")
	}
	if _, err := x11.create(context.Background(), Mode{1920, 1080, 1, 60}); !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "X11") {
		t.Fatalf("x11: %v", err)
	}
}

func writeSpecs(t *testing.T, dir string, specs ...VirtualSpec) {
	t.Helper()
	data, _ := json.Marshal(virtualSpecFile{Version: 1, Displays: specs})
	if err := os.WriteFile(filepath.Join(dir, VirtualDisplaysFileName), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSavedSpecsRestoreOnEachCompositor(t *testing.T) {
	ctx := context.Background()
	specs := []VirtualSpec{{Width: 1920, Height: 1080, RefreshHz: 60}, {Width: 1280, Height: 800, HiDPI: true, RefreshHz: 60}}

	t.Run("hyprland", func(t *testing.T) {
		dir := t.TempDir()
		writeSpecs(t, dir, specs...)
		f := &fakeCompositor{t: t}
		m := &Manager{backend: hyprBackend(f)}
		m.RestoreVirtualDisplays(ctx, dir)
		if len(f.outputs) != 2 || !f.outputs[1].matches(Mode{1280, 800, 2, 60}) {
			t.Fatalf("outputs: %+v", f.outputs)
		}
		if got := readSpecs(t, dir); len(got) != 2 {
			t.Fatalf("specs: %+v", got)
		}
		if err := m.Close(); err != nil || len(f.outputs) != 0 {
			t.Fatalf("close left outputs: %+v %v", f.outputs, err)
		}
	})
	t.Run("sway", func(t *testing.T) {
		dir := t.TempDir()
		writeSpecs(t, dir, specs...)
		f := &fakeCompositor{t: t}
		m := &Manager{backend: swayBackend(f)}
		m.RestoreVirtualDisplays(ctx, dir)
		if len(f.outputs) != 2 || f.outputs[0].name != "HEADLESS-1" {
			t.Fatalf("outputs: %+v", f.outputs)
		}
		if err := m.Remove(ctx, "HEADLESS-1"); err != nil {
			t.Fatal(err)
		}
		if got := readSpecs(t, dir); len(got) != 1 || !got[0].HiDPI {
			t.Fatalf("specs after remove: %+v", got)
		}
	})
	t.Run("gnome", func(t *testing.T) {
		dir := t.TempDir()
		writeSpecs(t, dir, specs...)
		reg := &virtualRegistry{}
		m := &Manager{backend: gnomeBackendFor(reg)}
		m.RestoreVirtualDisplays(ctx, dir)
		ds := reg.displays()
		// The HiDPI spec cannot exist on GNOME and is forgotten.
		if len(ds) != 1 || ds[0].ID != "gnome-virtual-1" || ds[0].State != StateActiveWhenShared {
			t.Fatalf("pending: %+v", ds)
		}
		if got := readSpecs(t, dir); len(got) != 1 || got[0].Width != 1920 {
			t.Fatalf("specs: %+v", got)
		}
	})
	t.Run("unsupported keeps specs", func(t *testing.T) {
		dir := t.TempDir()
		writeSpecs(t, dir, specs...)
		m := &Manager{backend: newLinuxBackend(envOf(map[string]string{"WAYLAND_DISPLAY": "wayland-0", "XDG_CURRENT_DESKTOP": "KDE"}), nil, nil, &virtualRegistry{})}
		m.RestoreVirtualDisplays(ctx, dir)
		if got := readSpecs(t, dir); len(got) != 2 {
			t.Fatalf("specs dropped: %+v", got)
		}
	})
}
