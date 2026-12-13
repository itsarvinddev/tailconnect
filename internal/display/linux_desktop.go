//go:build linux

package display

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type desktopKind int

const (
	desktopHeadless desktopKind = iota
	desktopX11
	desktopHyprland
	desktopSway
	desktopGNOME
	desktopOtherWayland
)

type desktop struct {
	kind desktopKind
	name string // For messages, e.g. "KDE".
}

func (d desktop) canCreate() bool {
	return d.kind == desktopHyprland || d.kind == desktopSway || d.kind == desktopGNOME
}

// detectDesktop identifies the session from the environment. Hyprland and
// Sway are recognised by their IPC variables so an engine started outside
// the graphical session can still reach them.
func detectDesktop(getenv func(string) string) desktop {
	env := func(key string) string { return strings.TrimSpace(getenv(key)) }
	if env("HYPRLAND_INSTANCE_SIGNATURE") != "" {
		return desktop{desktopHyprland, "Hyprland"}
	}
	if env("SWAYSOCK") != "" {
		return desktop{desktopSway, "Sway"}
	}
	if env("WAYLAND_DISPLAY") != "" {
		var first string
		for _, part := range strings.Split(env("XDG_CURRENT_DESKTOP"), ":") {
			part = strings.TrimSpace(part)
			if strings.EqualFold(part, "GNOME") {
				return desktop{desktopGNOME, "GNOME"}
			}
			if first == "" {
				first = part
			}
		}
		if first == "" || len(first) > 32 {
			first = "this Wayland desktop"
		}
		return desktop{desktopOtherWayland, first}
	}
	if env("DISPLAY") != "" {
		return desktop{desktopX11, "X11"}
	}
	return desktop{desktopHeadless, "a headless session"}
}

// commandRunner runs an external program without a shell and returns its
// standard output. Tests replace it; production uses runCommand.
type commandRunner func(ctx context.Context, name string, args ...string) ([]byte, error)

const (
	commandTimeout     = 5 * time.Second
	commandOutputLimit = 1 << 20
	commandErrorLimit  = 512
)

func (r commandRunner) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	return r(ctx, name, args...)
}

type cappedBuffer struct {
	bytes.Buffer
	limit     int
	truncated bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if room := b.limit - b.Len(); room < len(p) {
		b.truncated = true
		if room > 0 {
			b.Buffer.Write(p[:room])
		}
		return len(p), nil
	}
	return b.Buffer.Write(p)
}

func runCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	stdout := &cappedBuffer{limit: commandOutputLimit}
	stderr := &cappedBuffer{limit: commandErrorLimit}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Run(); err != nil {
		return stdout.Bytes(), fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(stderr.String()))
	}
	if stdout.truncated {
		return nil, fmt.Errorf("%s: output exceeds %d bytes", name, commandOutputLimit)
	}
	return stdout.Bytes(), nil
}

var outputNamePattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,32}$`)

func validOutputName(name string) error {
	if !outputNamePattern.MatchString(name) {
		return fmt.Errorf("%w: output name %q", ErrInvalid, name)
	}
	return nil
}

// formatHz prints a refresh rate without a trailing fraction when whole.
func formatHz(hz float64) string {
	return strconv.FormatFloat(math.Round(hz*1000)/1000, 'f', -1, 64)
}

func formatScale(scale float64) string {
	return strconv.FormatFloat(scale, 'f', -1, 64)
}
