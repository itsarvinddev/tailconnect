//go:build darwin

package windowdrop

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const probeTimeout = 400 * time.Millisecond

var errBridgeUnavailable = errors.New("native window probe unavailable")

type darwinProber struct{}

// NewPlatformProber returns the macOS probe, answered by the TailConnect app
// over its private overlay socket.
func NewPlatformProber() Prober { return darwinProber{} }

// ConsoleUnlocked defers to the engine's macOS console status, which the
// caller checks separately.
func ConsoleUnlocked() bool { return true }

func (darwinProber) Probe(ctx context.Context, p Point) (Result, error) {
	path, nonce := os.Getenv("TAILASSIST_DARWIN_OVERLAY_SOCK"), os.Getenv("TAILASSIST_NATIVE_UPDATE_NONCE")
	if !filepath.IsAbs(path) || len(nonce) < 32 || len(nonce) > 128 {
		return None(), errBridgeUnavailable
	}
	info, err := os.Lstat(path)
	if err != nil {
		return None(), errBridgeUnavailable
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || owner.Uid != uint32(os.Getuid()) || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm()&0o077 != 0 {
		return None(), errBridgeUnavailable
	}
	bounded, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(bounded, "unix", path)
	if err != nil {
		return None(), errBridgeUnavailable
	}
	defer conn.Close()
	deadline, _ := bounded.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return None(), err
	}
	stop := context.AfterFunc(bounded, func() { _ = conn.Close() })
	defer stop()
	captureID := ""
	if strings.HasPrefix(p.CaptureID, "cg-") {
		captureID = p.CaptureID
	}
	if err := json.NewEncoder(conn).Encode(struct {
		Kind      string  `json:"kind"`
		Nonce     string  `json:"nonce"`
		X         float64 `json:"x"`
		Y         float64 `json:"y"`
		CaptureID string  `json:"capture_id,omitempty"`
	}{"window_probe", nonce, p.X, p.Y, captureID}); err != nil {
		return None(), errBridgeUnavailable
	}
	line, err := bufio.NewReaderSize(conn, 1024).ReadSlice('\n')
	if err != nil {
		return None(), errBridgeUnavailable
	}
	var reply Result
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&reply); err != nil || decoder.Decode(new(any)) != io.EOF {
		return None(), errors.New("invalid native window probe reply")
	}
	return Normalize(reply), nil
}
