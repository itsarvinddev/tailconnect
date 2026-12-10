//go:build linux

package clipboard

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

// SystemSyncer integrates with Linux Wayland (wl-clipboard) or X11 (xclip/xsel)
// while inspecting password-manager MIME hints (x-kde-passwordManagerHint) so
// sensitive entries are marked Sensitive=true and skipped by LoopGuard.
//
// On Wayland sessions, background watching uses event-driven `wl-paste --watch`
// (which requires the compositor's data-control protocol, e.g. KDE Plasma or
// wlroots/Sway/Hyprland) and NEVER falls back to periodic `wl-paste` polling:
// on GNOME/Mutter, polling `wl-paste` spawns transient XDG toplevel windows
// every tick, causing the Ubuntu/GNOME Dock to repeatedly expand and shrink.
type SystemSyncer struct {
	PollInterval time.Duration
	getenv       func(string) string
	lookPath     func(string) (string, error)
}

// NewPlatformSyncer returns the Linux OS clipboard syncer.
func NewPlatformSyncer() Syncer {
	return &SystemSyncer{PollInterval: 750 * time.Millisecond}
}

func (s *SystemSyncer) getEnv(key string) string {
	if s.getenv != nil {
		return s.getenv(key)
	}
	return os.Getenv(key)
}

func (s *SystemSyncer) findBin(name string) (string, error) {
	if s.lookPath != nil {
		return s.lookPath(name)
	}
	return exec.LookPath(name)
}

func (s *SystemSyncer) isWayland() bool {
	if strings.TrimSpace(s.getEnv("WAYLAND_DISPLAY")) != "" {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(s.getEnv("XDG_SESSION_TYPE")), "wayland")
}

// CanPollInBackground reports false on Wayland because periodic `wl-paste` /
// `wl-copy` invocations spawn transient XDG toplevel windows on GNOME/Mutter,
// causing the Ubuntu/GNOME dock to repeatedly expand and introducing desktop lag.
func (s *SystemSyncer) CanPollInBackground() bool {
	return !s.isWayland()
}

func (s *SystemSyncer) Read(ctx context.Context) (Item, error) {
	if s.isWayland() {
		if wlPaste, err := s.findBin("wl-paste"); err == nil {
			return readWaylandClipboard(ctx, wlPaste)
		}
	}

	if xclip, err := s.findBin("xclip"); err == nil {
		out, err := exec.CommandContext(ctx, xclip, "-o", "-selection", "clipboard").Output()
		if err != nil {
			return Item{}, err
		}
		return Item{MIMEType: "text/plain", Data: out}, nil
	}

	if wlPaste, err := s.findBin("wl-paste"); err == nil {
		return readWaylandClipboard(ctx, wlPaste)
	}

	return Item{}, errors.New("no Linux clipboard utility (wl-paste/xclip) found")
}

func readWaylandClipboard(ctx context.Context, wlPaste string) (Item, error) {
	// Check offered MIME types for KDE/GNOME password manager secret hint.
	if typesOut, tErr := exec.CommandContext(ctx, wlPaste, "--list-types").Output(); tErr == nil {
		if strings.Contains(strings.ToLower(string(typesOut)), "passwordmanagerhint") {
			return Item{MIMEType: "text/plain", Sensitive: true}, nil
		}
	}
	out, err := exec.CommandContext(ctx, wlPaste, "--no-newline").Output()
	if err != nil {
		return Item{}, err
	}
	return Item{MIMEType: "text/plain", Data: out}, nil
}

func (s *SystemSyncer) Write(ctx context.Context, item Item) error {
	if item.Sensitive {
		return ErrSensitiveContent
	}
	if s.isWayland() {
		if wlCopy, err := s.findBin("wl-copy"); err == nil {
			cmd := exec.CommandContext(ctx, wlCopy)
			cmd.Stdin = bytes.NewReader(item.Data)
			return cmd.Run()
		}
	}
	if xclip, err := s.findBin("xclip"); err == nil {
		cmd := exec.CommandContext(ctx, xclip, "-i", "-selection", "clipboard")
		cmd.Stdin = bytes.NewReader(item.Data)
		return cmd.Run()
	}
	if wlCopy, err := s.findBin("wl-copy"); err == nil {
		cmd := exec.CommandContext(ctx, wlCopy)
		cmd.Stdin = bytes.NewReader(item.Data)
		return cmd.Run()
	}
	return errors.New("no Linux clipboard utility (wl-copy/xclip) found")
}

func (s *SystemSyncer) Watch(ctx context.Context) (<-chan Item, error) {
	if s.isWayland() {
		return s.watchWayland(ctx)
	}
	if strings.TrimSpace(s.getEnv("DISPLAY")) == "" {
		return nil, errors.New("no X11 DISPLAY set for clipboard watching")
	}
	if _, err := s.findBin("xclip"); err != nil {
		return nil, errors.New("xclip not found for X11 clipboard watching")
	}

	interval := s.PollInterval
	if interval <= 0 {
		interval = 750 * time.Millisecond
	}
	ch := make(chan Item, 4)
	go func() {
		defer close(ch)
		var lastHash string
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				item, err := s.Read(ctx)
				if err != nil {
					continue
				}
				h := ComputeSHA256(item.Data)
				if item.Sensitive || h != lastHash {
					lastHash = h
					select {
					case ch <- item:
					default:
					}
				}
			}
		}
	}()
	return ch, nil
}

// watchWayland uses event-driven `wl-paste --watch` so background clipboard
// monitoring creates zero Wayland surfaces. On compositors without the
// wlroots/ext data-control protocol (such as GNOME/Mutter), `wl-paste --watch`
// exits immediately without creating any window and Watch returns cleanly
// instead of polling.
func (s *SystemSyncer) watchWayland(ctx context.Context) (<-chan Item, error) {
	wlPaste, err := s.findBin("wl-paste")
	if err != nil {
		return nil, errors.New("wl-paste not found for Wayland clipboard watching")
	}
	echoBin, err := s.findBin("echo")
	if err != nil {
		echoBin = "echo"
	}

	cmd := exec.CommandContext(ctx, wlPaste, "--watch", echoBin, "changed")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, err
	}

	ch := make(chan Item, 4)
	go func() {
		defer close(ch)
		defer func() { _ = cmd.Wait() }()

		var lastHash string
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if ctx.Err() != nil {
				return
			}
			readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			item, readErr := readWaylandClipboard(readCtx, wlPaste)
			cancel()
			if readErr != nil {
				continue
			}
			h := ComputeSHA256(item.Data)
			if item.Sensitive || h != lastHash {
				lastHash = h
				select {
				case ch <- item:
				default:
				}
			}
		}
	}()
	return ch, nil
}
