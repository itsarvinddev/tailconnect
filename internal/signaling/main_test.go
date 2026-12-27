package signaling

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	// On a live Wayland session the default capturer opens the xdg-desktop-portal screen picker and waits for a person.
	if os.Getenv("TAILCONNECT_TEST_LIVE_DESKTOP") != "1" {
		_ = os.Unsetenv("WAYLAND_DISPLAY")
	}
	os.Exit(m.Run())
}
