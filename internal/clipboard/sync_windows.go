//go:build windows

package clipboard

import (
	"bytes"
	"context"
	"os/exec"
	"time"
)

// SystemSyncer integrates with Windows clipboard utilities cleanly without CGo.
type SystemSyncer struct {
	PollInterval time.Duration
}

// NewPlatformSyncer returns the Windows OS clipboard syncer.
func NewPlatformSyncer() Syncer {
	return &SystemSyncer{PollInterval: 750 * time.Millisecond}
}

func (s *SystemSyncer) Read(ctx context.Context) (Item, error) {
	out, err := exec.CommandContext(ctx, "powershell", "-NoProfile", "-Command", "Get-Clipboard -Raw").Output()
	if err != nil {
		return Item{}, err
	}
	return Item{MIMEType: "text/plain", Data: out}, nil
}

func (s *SystemSyncer) Write(ctx context.Context, item Item) error {
	if item.Sensitive {
		return ErrSensitiveContent
	}
	cmd := exec.CommandContext(ctx, "clip")
	cmd.Stdin = bytes.NewReader(item.Data)
	return cmd.Run()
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
				if h != lastHash {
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
