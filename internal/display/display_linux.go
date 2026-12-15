//go:build linux

package display

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type xrandrBackend struct{ path string }

func newBackend() backend {
	return newLinuxBackend(os.Getenv, runCommand, exec.LookPath, gnomeVirtuals)
}

// linuxBackend picks the compositor-specific backend on every call, because
// the engine can outlive the graphical session it started in.
type linuxBackend struct {
	getenv   func(string) string
	lookPath func(string) (string, error)
	hypr     *outputBackend
	sway     *outputBackend
	gnome    *gnomeBackend
}

func newLinuxBackend(getenv func(string) string, run commandRunner, lookPath func(string) (string, error), reg *virtualRegistry) *linuxBackend {
	return &linuxBackend{
		getenv:   getenv,
		lookPath: lookPath,
		hypr:     newOutputBackend("hyprland", hyprctlTool{run}),
		sway:     newOutputBackend("sway", swaymsgTool{run}),
		gnome:    &gnomeBackend{reg: reg},
	}
}

func (b *linuxBackend) active() (backend, desktop) {
	d := detectDesktop(b.getenv)
	switch d.kind {
	case desktopHyprland:
		return b.hypr, d
	case desktopSway:
		return b.sway, d
	case desktopGNOME:
		return b.gnome, d
	case desktopOtherWayland:
		return &unsupportedBackend{"wayland", fmt.Sprintf("Display mode changes are managed by your Wayland compositor (%s). Use its display settings; TailConnect cannot create virtual displays on %s.", d.name, d.name)}, d
	case desktopX11:
		path, err := b.lookPath("xrandr")
		if err != nil {
			return &unsupportedBackend{"x11", "Install xrandr to select existing display modes."}, d
		}
		return &xrandrBackend{path: path}, d
	default:
		return &unsupportedBackend{"headless", "No X11 session is active. Start a real or virtual display server before changing display modes."}, d
	}
}

func (b *linuxBackend) status(ctx context.Context) (Status, error) {
	active, _ := b.active()
	return active.status(ctx)
}

func (b *linuxBackend) create(ctx context.Context, m Mode) (Display, error) {
	active, d := b.active()
	if !d.canCreate() {
		return Display{}, fmt.Errorf("%w: TailConnect cannot create virtual displays on %s", ErrUnsupported, d.name)
	}
	if len(b.ownedVirtualIDs()) >= maxVirtualDisplays {
		return Display{}, fmt.Errorf("at most four TailConnect virtual displays may be active")
	}
	return active.create(ctx, m)
}

func (b *linuxBackend) remove(ctx context.Context, id string) error {
	active, _ := b.active()
	return active.remove(ctx, id)
}

func (b *linuxBackend) setMode(ctx context.Context, id string, m Mode) error {
	active, _ := b.active()
	return active.setMode(ctx, id, m)
}

func (b *linuxBackend) close() error {
	return errors.Join(b.hypr.close(), b.sway.close(), b.gnome.close())
}

func (b *linuxBackend) ownedVirtualIDs() []string {
	ids := b.hypr.ownedVirtualIDs()
	ids = append(ids, b.sway.ownedVirtualIDs()...)
	return append(ids, b.gnome.ownedVirtualIDs()...)
}

func (b *linuxBackend) canRestoreVirtual() bool {
	_, d := b.active()
	return d.canCreate()
}

var resolutionPattern = regexp.MustCompile(`^([0-9]+)x([0-9]+)$`)

func parseXrandr(data string) []Display {
	displays := []Display{}
	current := -1
	for _, line := range strings.Split(data, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		if line[0] != ' ' && line[0] != '\t' {
			current = -1
			if fields[1] == "connected" {
				displays = append(displays, Display{ID: fields[0], Name: fields[0], Modes: []Mode{}})
				current = len(displays) - 1
			}
			continue
		}
		if current < 0 {
			continue
		}
		match := resolutionPattern.FindStringSubmatch(fields[0])
		if match == nil {
			continue
		}
		w, _ := strconv.Atoi(match[1])
		h, _ := strconv.Atoi(match[2])
		for _, raw := range fields[1:] {
			hz, err := strconv.ParseFloat(strings.TrimRight(raw, "*+"), 64)
			if err != nil {
				continue
			}
			mode := Mode{w, h, 1, hz}
			if mode.Validate() != nil {
				continue
			}
			displays[current].Modes = append(displays[current].Modes, mode)
			if strings.Contains(raw, "*") {
				displays[current].Current = mode
			}
		}
	}
	return displays
}
func (b *xrandrBackend) status(ctx context.Context) (Status, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, b.path, "--query").Output()
	if err != nil {
		return Status{}, fmt.Errorf("query X11 displays: %w", err)
	}
	return Status{Backend: "xrandr", CanSetMode: true, Hint: "Select an existing mode advertised by X11. Creating virtual outputs requires a display driver or virtual display server.", Displays: parseXrandr(string(out))}, nil
}
func (*xrandrBackend) create(context.Context, Mode) (Display, error) {
	return Display{}, ErrUnsupported
}
func (*xrandrBackend) remove(context.Context, string) error { return ErrUnsupported }
func (b *xrandrBackend) setMode(ctx context.Context, id string, mode Mode) error {
	status, err := b.status(ctx)
	if err != nil {
		return err
	}
	found := false
	for _, d := range status.Displays {
		if d.ID != id {
			continue
		}
		for _, m := range d.Modes {
			if modeMatches(m, mode) {
				found = true
			}
		}
	}
	if !found {
		return ErrNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, b.path, "--output", id, "--mode", fmt.Sprintf("%dx%d", mode.Width, mode.Height), "--rate", strconv.FormatFloat(mode.RefreshHz, 'f', 2, 64)).CombinedOutput()
	if err != nil {
		return fmt.Errorf("set X11 mode: %w: %.512s", err, out)
	}
	return nil
}
func (*xrandrBackend) close() error { return nil }
