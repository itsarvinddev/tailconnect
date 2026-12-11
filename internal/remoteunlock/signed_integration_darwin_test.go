//go:build darwin

package remoteunlock

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The native integration runner installs this test host inside a disposable,
// fully signed application. No registration, capture or HID action is performed.
func TestSignedApplicationBridgeIntegration(t *testing.T) {
	bundle := os.Getenv("TAILASSIST_TEST_SIGNED_APP_BUNDLE")
	if bundle == "" {
		t.Skip("requires an isolated signed application fixture")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(executable) != filepath.Join(bundle, "Contents", "MacOS") {
		t.Fatal("test host must run inside the signed fixture")
	}
	m := NewManager()
	defer m.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	status := m.Status(ctx)
	if !status.Supported || !status.Signed {
		t.Fatalf("actual signed-parent bridge failed: %+v", status)
	}
	if status.BundlePath != bundle || status.BundleIdentifier != "dev.itsarvind.tailassist" {
		t.Fatalf("SMAppService resolved the wrong main bundle: %+v", status)
	}
	t.Logf("signed parent and outer bundle verified; SMAppService registration=%s", status.Registration)
	t.Logf("helper connected=%t input_ready=%t capture_ready=%t lock_state_known=%t locked=%t hint=%q", status.Connected, status.InputReady, status.CaptureReady, status.LockStateKnown, status.Locked, status.Hint)
	if status.LeaseActive || status.Streaming {
		t.Fatal("read-only status acquired control or started capture")
	}
}
