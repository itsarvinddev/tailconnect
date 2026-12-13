//go:build darwin && !cgo

package input

import (
	"bufio"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/itsarvinddev/tailassist/internal/protocol"
)

// Exercise the packaged GUI path with an in-memory pipe. Never open the
// machine's real HID socket or run the standalone injector.
func TestGuardedDarwinPointerBridge(t *testing.T) {
	t.Setenv("TAILASSIST_DARWIN_HID_SOCK", filepath.Join(t.TempDir(), "absent"))
	host, bridge := net.Pipe()
	defer bridge.Close()
	defer host.Close()
	deadline := time.Now().Add(3 * time.Second)
	_ = host.SetDeadline(deadline)
	_ = bridge.SetDeadline(deadline)
	driver := NewPlatformInjector().(*DarwinInjector)
	driver.sockConn = host
	driver.sockWriter = bufio.NewWriter(host)
	// A failed attempt to use the legacy stand-alone route returns an error
	// distinct from permission denied without ever launching a helper.
	f := filepath.Join(t.TempDir(), "inert")
	if err := os.WriteFile(f, nil, 0600); err != nil {
		t.Fatal(err)
	}
	driver.helperPath = f
	const selected = "cg-782-60"
	move := protocol.InputEvent{Kind: protocol.InputMouseMove, X: 0, Y: 1, DisplayID: "cg-123-99"}
	done := make(chan error, 1)
	go func() { done <- driver.InjectOnDisplay(t.Context(), move, selected) }()
	var request struct {
		Kind      string `json:"kind"`
		DisplayID string `json:"capture_id"`
		X, Y      *float64
	}
	if err := json.NewDecoder(bridge).Decode(&request); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil || request.Kind != "mouse_move" || request.DisplayID != selected || request.X == nil || *request.X != 0 || request.Y == nil || *request.Y != 1 {
		t.Fatal("GUI bridge lost the pinned identity or omitted a zero coordinate")
	}
	_ = bridge.Close()
	if err := driver.InjectOnDisplay(t.Context(), move, selected); !errors.Is(err, ErrPermissionDenied) {
		t.Fatal("pinned pointer fell back after loss of GUI bridge")
	}
}

// Virtual key code 0 is the A key. An omitted keycode is ignored by the GUI
// bridge, so the key would never be typed.
func TestKeyCommandCarriesKeycodeZero(t *testing.T) {
	code := uint16(0)
	raw, err := json.Marshal(darwinHIDCmd{Kind: "key_down", Keycode: &code})
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if got, ok := decoded["keycode"]; !ok || got != float64(0) {
		t.Fatalf("key command lost keycode 0: %s", raw)
	}
	raw, _ = json.Marshal(darwinHIDCmd{Kind: "mouse_move"})
	decoded = nil
	_ = json.Unmarshal(raw, &decoded)
	if _, ok := decoded["keycode"]; ok {
		t.Fatalf("pointer command carries a keycode: %s", raw)
	}
}
