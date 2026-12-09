//go:build linux

package clipboard

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"
)

// SystemSyncer integrates with Linux Wayland (wl-clipboard) or X11 (xclip/xsel)
// while inspecting password-manager MIME hints (x-kde-passwordManagerHint) so
// sensitive entries are marked Sensitive=true and skipped by LoopGuard.
type SystemSyncer struct {
	PollInterval time.Duration
}

// NewPlatformSyncer returns the Linux OS clipboard syncer.
func NewPlatformSyncer() Syncer {
	return &SystemSyncer{PollInterval: 750 * time.Millisecond}
}

func (s *SystemSyncer) Read(ctx context.Context) (Item, error) {
	if wlPaste, err := exec.LookPath("wl-paste"); err == nil {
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

	if xclip, err := exec.LookPath("xclip"); err == nil {
		out, err := exec.CommandContext(ctx, xclip, "-o", "-selection", "clipboard").Output()
		if err != nil {
			return Item{}, err
		}
		return Item{MIMEType: "text/plain", Data: out}, nil
	}

	return Item{}, errors.New("no Linux clipboard utility (wl-paste/xclip) found")
}

func (s *SystemSyncer) Write(ctx context.Context, item Item) error {
	if item.Sensitive {
		return ErrSensitiveContent
	}
	if wlCopy, err := exec.LookPath("wl-copy"); err == nil {
		cmd := exec.CommandContext(ctx, wlCopy)
		cmd.Stdin = bytes.NewReader(item.Data)
		return cmd.Run()
	}
	if xclip, err := exec.LookPath("xclip"); err == nil {
		cmd := exec.CommandContext(ctx, xclip, "-i", "-selection", "clipboard")
		cmd.Stdin = bytes.NewReader(item.Data)
		return cmd.Run()
	}
	return errors.New("no Linux clipboard utility (wl-copy/xclip) found")
}

func (s *SystemSyncer) Watch(ctx context.Context) (<-chan Item, error) {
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
