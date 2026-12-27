package input

import (
	"math"
	"strings"
	"testing"
)

func TestHIDToLinuxEvdevInternationalKeys(t *testing.T) {
	for hid, want := range map[uint16]uint16{
		hidKeyNonUSHash:     43,
		hidKeyIntlBackslash: 86,
		hidKeyIntlRo:        89,
		hidKeyIntlYen:       124,
	} {
		got, ok := HIDToLinuxEvdev(hid)
		if !ok || got != want {
			t.Fatalf("HIDToLinuxEvdev(%d) = (%d, %v), want (%d, true)", hid, got, ok, want)
		}
	}
}

func TestPortalPointerCoords(t *testing.T) {
	x, y := portalPointerCoords(0.5, 0.25, 2560, 1440)
	if x != 1280 || y != 360 {
		t.Fatalf("portalPointerCoords(0.5,0.25,2560,1440) = (%v,%v), want (1280,360)", x, y)
	}
	x, y = portalPointerCoords(-0.5, 2.0, 1920, 1080)
	if x != 0 || y != 1080 {
		t.Fatalf("clamped coords = (%v,%v), want (0,1080)", x, y)
	}
	x, y = portalPointerCoords(math.NaN(), math.Inf(1), 0, 0)
	if x != 0 || y != defaultPortalStreamH {
		t.Fatalf("NaN/Inf/default dims = (%v,%v), want (0,%d)", x, y, defaultPortalStreamH)
	}
}

func TestAccumulatePortalWheel(t *testing.T) {
	accum := 0.0
	var totalSteps int32
	for range 6 {
		var steps int32
		steps, accum = accumulatePortalWheel(accum, 40)
		totalSteps += steps
	}
	if totalSteps != 2 || accum != 0 {
		t.Fatalf("6x40 wheel = (steps=%d, accum=%v), want (2, 0)", totalSteps, accum)
	}
	steps, rem := accumulatePortalWheel(0, -180)
	if steps != -1 || rem != -60 {
		t.Fatalf("-180 wheel = (%d, %v), want (-1, -60)", steps, rem)
	}
}

func TestLinuxInputProbeStatus(t *testing.T) {
	if ready, hint := linuxInputProbeStatus(true, true, false, false); !ready || hint != "" {
		t.Fatalf("uinput ready = (%v, %q)", ready, hint)
	}
	if ready, hint := linuxInputProbeStatus(false, true, false, true); !ready || hint != "" {
		t.Fatalf("wayland RemoteDesktop available = (%v, %q)", ready, hint)
	}
	if ready, hint := linuxInputProbeStatus(false, true, true, false); !ready || hint != "" {
		t.Fatalf("wayland RemoteDesktop active = (%v, %q)", ready, hint)
	}
	if ready, hint := linuxInputProbeStatus(false, true, false, false); ready || !strings.Contains(hint, "RemoteDesktop") {
		t.Fatalf("wayland without uinput or portal = (%v, %q)", ready, hint)
	}
	if ready, hint := linuxInputProbeStatus(false, false, false, true); ready || !strings.Contains(hint, "70-tailconnect-uinput.rules") {
		t.Fatalf("x11 without uinput = (%v, %q)", ready, hint)
	}
	for _, wayland := range []bool{true, false} {
		_, hint := linuxInputProbeStatus(false, wayland, false, false)
		if !strings.Contains(hint, "Allow control") || strings.Contains(hint, ".deb") || strings.Contains(hint, ".rpm") {
			t.Fatalf("hint must point at the in-app button on every distribution: %q", hint)
		}
	}
}
