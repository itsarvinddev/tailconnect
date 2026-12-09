package input

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/itsarvinddev/tailassist/internal/protocol"
)

type recordingInjector struct {
	mu          sync.Mutex
	events      []protocol.InputEvent
	releaseHits int
}

func (r *recordingInjector) BackendName() string { return "test-recorder" }

func (r *recordingInjector) Inject(_ context.Context, ev protocol.InputEvent) error {
	r.mu.Lock()
	r.events = append(r.events, ev)
	r.mu.Unlock()
	return nil
}

func (r *recordingInjector) ReleaseAll(_ context.Context) error {
	r.mu.Lock()
	r.releaseHits++
	r.mu.Unlock()
	return nil
}

func TestPermissionGuardDefaultViewOnlyAndPanicRevoke(t *testing.T) {
	ctx := context.Background()
	guard := NewPermissionGuard()
	rec := &recordingInjector{}
	guarded := NewGuardedInjector(guard, rec)

	ev := protocol.InputEvent{Kind: protocol.InputMouseMove, X: 0.25, Y: 0.75}

	// View-only default denies injection.
	if err := guarded.InjectForPeer(ctx, "p_guest", ev); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("expected ErrPermissionDenied by default, got %v", err)
	}

	// Grant enables injection.
	guard.Grant("p_guest")
	guard.Grant("p_peer2")
	if err := guarded.InjectForPeer(ctx, "p_guest", ev); err != nil {
		t.Fatalf("expected injection to succeed after Grant: %v", err)
	}
	if len(rec.events) != 1 {
		t.Fatalf("expected 1 recorded event, got %d", len(rec.events))
	}

	// PanicRevoke immediately revokes ALL peers and triggers ReleaseAll.
	if err := guard.PanicRevoke(ctx, rec); err != nil {
		t.Fatalf("PanicRevoke failed: %v", err)
	}
	if guard.CanInject("p_guest") || guard.CanInject("p_peer2") {
		t.Fatal("expected all grants cleared after PanicRevoke")
	}
	if rec.releaseHits != 1 {
		t.Fatalf("expected ReleaseAll called once, got %d", rec.releaseHits)
	}
	if guard.PanicCount() != 1 {
		t.Fatalf("expected PanicCount=1, got %d", guard.PanicCount())
	}
	if err := guarded.InjectForPeer(ctx, "p_guest", ev); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("expected ErrPermissionDenied after PanicRevoke, got %v", err)
	}
}

func TestKeymapTranslationsAndPanicHotkeyChord(t *testing.T) {
	// USB HID 4 ('A'), 40 (Enter), 41 (Escape), 224 (LeftCtrl)
	for _, tc := range []struct {
		hid   uint16
		linux uint16
		win   uint16
		mac   uint16
	}{
		{4, 30, 0x41, 0x00},
		{40, 28, 0x0D, 0x24},
		{41, 1, 0x1B, 0x35},
		{88, 96, 0x0D, 0x4C},  // KP Enter
		{89, 79, 0x61, 0x53},  // KP 1
		{100, 86, 0xE2, 0x0A}, // IntlBackslash
		{224, 29, 0xA2, 0x3B},
	} {
		if got, ok := HIDToLinuxEvdev(tc.hid); !ok || got != tc.linux {
			t.Fatalf("HIDToLinuxEvdev(%d) = (%d, %v), want (%d, true)", tc.hid, got, ok, tc.linux)
		}
		if got, ok := HIDToWindowsVK(tc.hid); !ok || got != tc.win {
			t.Fatalf("HIDToWindowsVK(%d) = (0x%X, %v), want (0x%X, true)", tc.hid, got, ok, tc.win)
		}
		if got, ok := HIDToDarwinKeyCode(tc.hid); !ok || got != tc.mac {
			t.Fatalf("HIDToDarwinKeyCode(%d) = (0x%X, %v), want (0x%X, true)", tc.hid, got, ok, tc.mac)
		}
	}

	cfg := DefaultPanicHotkey()
	if !MatchPanicChord(cfg, []string{"ctrl", "alt", "shift"}, 42) {
		t.Fatal("expected DefaultPanicHotkey to match Ctrl+Alt+Shift+Backspace")
	}
	if MatchPanicChord(cfg, []string{"ctrl", "shift"}, 42) {
		t.Fatal("expected partial modifier chord not to trigger panic")
	}
	if MatchPanicChord(cfg, []string{"ctrl", "alt", "shift"}, 4) {
		t.Fatal("expected wrong key not to trigger panic")
	}
}

func TestTypeTextExpansionAndProbeInjector(t *testing.T) {
	ctx := context.Background()
	guard := NewPermissionGuard()
	rec := &recordingInjector{}
	guarded := NewGuardedInjector(guard, rec)

	guard.Grant("p_guest")
	if err := guarded.InjectForPeer(ctx, "p_guest", protocol.InputEvent{
		Kind: protocol.InputTypeText,
		Text: "Hi!\n",
	}); err != nil {
		t.Fatalf("InjectForPeer(type_text) failed: %v", err)
	}

	// 'H' (Shift down, H down, H up, Shift up = 4) + 'i' (2) + '!' (4) + '\n' (2) = 12 events.
	if len(rec.events) != 12 {
		t.Fatalf("expected 12 key events for %q, got %d: %+v", "Hi!\n", len(rec.events), rec.events)
	}
	if rec.events[0].Kind != protocol.InputKeyDown || rec.events[0].HIDCode != hidLeftShift {
		t.Fatalf("expected Shift down first, got %+v", rec.events[0])
	}
	if rec.events[1].Kind != protocol.InputKeyDown || rec.events[1].HIDCode != 11 {
		t.Fatalf("expected 'H' (HID 11) down second, got %+v", rec.events[1])
	}
	if rec.events[len(rec.events)-1].Kind != protocol.InputKeyUp || rec.events[len(rec.events)-1].HIDCode != 40 {
		t.Fatalf("expected Enter up last, got %+v", rec.events[len(rec.events)-1])
	}

	backend, ready, hint := ProbeInjector(rec)
	if backend != "test-recorder" || !ready || hint != "" {
		t.Fatalf("ProbeInjector(rec) = (%q, %v, %q)", backend, ready, hint)
	}
	backend, ready, _ = ProbeInjector(nil)
	if backend != "none" || ready {
		t.Fatalf("ProbeInjector(nil) = (%q, %v)", backend, ready)
	}
}
