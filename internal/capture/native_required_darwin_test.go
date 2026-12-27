//go:build darwin

package capture

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestRequiredNativeCaptureDoesNotFallBackWhenBridgeUnavailable(t *testing.T) {
	t.Setenv("TAILCONNECT_DARWIN_CAPTURE_SOCK", filepath.Join(t.TempDir(), "missing.sock"))
	c := NewPlatformCapturer()
	defer c.Stop()
	err := c.Start(context.Background(), CaptureOptions{DisplayID: "display-999", Codec: "h264", RequireNative: true})
	if err == nil || !strings.Contains(err.Error(), "native macOS capture bridge") || c.IsRunning() {
		t.Fatalf("unavailable isolated bridge must fail without starting another capture backend: %v", err)
	}
}
