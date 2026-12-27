//go:build darwin

package privacy

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	darwinBackendName     = "darwin-curtain"
	darwinUnavailableHint = "Launch the TailConnect macOS desktop app to use Privacy Screen."
	darwinDialTimeout     = 500 * time.Millisecond
	darwinIOTimeout       = 500 * time.Millisecond
)

type darwinPrivacyCmd struct {
	Cmd     string `json:"cmd"`
	Enabled *bool  `json:"enabled,omitempty"`
}

type darwinPrivacyEvent struct {
	Event   string `json:"event"`
	Enabled *bool  `json:"enabled,omitempty"`
}

type darwinDriver struct {
	mu      sync.Mutex
	enabled bool
}

func newPlatformDriver() Driver {
	return &darwinDriver{}
}

func darwinOverlaySockPath() string {
	if p := strings.TrimSpace(os.Getenv("TAILCONNECT_DARWIN_OVERLAY_SOCK")); p != "" {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		cand := filepath.Join(home, "Library", "Caches", "TailConnect", "overlay.sock")
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return ""
}

func (d *darwinDriver) Status() Status {
	d.mu.Lock()
	defer d.mu.Unlock()

	sockPath := darwinOverlaySockPath()
	if sockPath == "" {
		d.enabled = false
		return Status{
			Supported: false,
			Enabled:   false,
			Backend:   darwinBackendName,
			Hint:      darwinUnavailableHint,
		}
	}
	conn, err := net.DialTimeout("unix", sockPath, darwinDialTimeout)
	if err != nil {
		d.enabled = false
		return Status{
			Supported: false,
			Enabled:   false,
			Backend:   darwinBackendName,
			Hint:      darwinUnavailableHint,
		}
	}
	defer func() { _ = conn.Close() }()

	if actual, ok := queryDarwinPrivacyState(conn); ok {
		d.enabled = actual
	}

	return Status{
		Supported: true,
		Enabled:   d.enabled,
		Backend:   darwinBackendName,
	}
}

func (d *darwinDriver) SetEnabled(enabled bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	sockPath := darwinOverlaySockPath()
	if sockPath == "" {
		d.enabled = false
		if !enabled {
			return nil
		}
		return fmt.Errorf("%w: %s", ErrUnsupported, darwinUnavailableHint)
	}

	conn, err := net.DialTimeout("unix", sockPath, darwinDialTimeout)
	if err != nil {
		d.enabled = false
		if !enabled {
			return nil
		}
		return fmt.Errorf("%w: %s", ErrUnsupported, darwinUnavailableHint)
	}
	defer func() { _ = conn.Close() }()

	en := enabled
	payload, err := json.Marshal(darwinPrivacyCmd{
		Cmd:     "privacy_screen",
		Enabled: &en,
	})
	if err != nil {
		return err
	}
	payload = append(payload, '\n')

	_ = conn.SetDeadline(time.Now().Add(darwinIOTimeout))
	if _, err := conn.Write(payload); err != nil {
		d.enabled = false
		if !enabled {
			return nil
		}
		return fmt.Errorf("send privacy screen command to macOS app: %w", err)
	}
	if actual, ok := readDarwinPrivacyReply(conn); ok {
		d.enabled = actual
	} else {
		d.enabled = enabled
	}
	return nil
}

func (d *darwinDriver) Close() error {
	return d.SetEnabled(false)
}

func queryDarwinPrivacyState(conn net.Conn) (bool, bool) {
	raw, err := json.Marshal(darwinPrivacyCmd{Cmd: "privacy_screen_status"})
	if err != nil {
		return false, false
	}
	raw = append(raw, '\n')
	_ = conn.SetDeadline(time.Now().Add(darwinIOTimeout))
	if _, err := conn.Write(raw); err != nil {
		return false, false
	}
	return readDarwinPrivacyReply(conn)
}

func readDarwinPrivacyReply(conn net.Conn) (bool, bool) {
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return false, false
	}
	var ev darwinPrivacyEvent
	if err := json.Unmarshal(line, &ev); err != nil || ev.Enabled == nil {
		return false, false
	}
	return *ev.Enabled, true
}
