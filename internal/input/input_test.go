package input

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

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

func TestDisplayMappingAndGuardedInjectorRemapping(t *testing.T) {
	ctx := context.Background()
	guard := NewPermissionGuard()
	rec := &recordingInjector{}
	guarded := NewGuardedInjector(guard, rec)
	guard.Grant("p_guest")

	// Dual-monitor layout:
	//   Monitor 0: 2560x1440 at (0, 0)
	//   Monitor 1: 1920x1080 at (2560, 360)
	//   Virtual desktop bounding box: 4480x1440 at (0, 0)
	guarded.SetDisplayMapping(DisplayMapping{
		VirtualX: 0,
		VirtualY: 0,
		VirtualW: 4480,
		VirtualH: 1440,
		TargetX:  2560,
		TargetY:  360,
		TargetW:  1920,
		TargetH:  1080,
	})

	// Center (0.5, 0.5) of Monitor 1 -> virtual pixel (3520, 900) -> (3520/4480, 900/1440).
	if err := guarded.InjectForPeer(ctx, "p_guest", protocol.InputEvent{
		Kind: protocol.InputMouseMove,
		X:    0.5,
		Y:    0.5,
	}); err != nil {
		t.Fatalf("InjectForPeer(mouse_move) failed: %v", err)
	}
	got := rec.events[len(rec.events)-1]
	wantX := 3520.0 / 4480.0
	wantY := 900.0 / 1440.0
	if diff := got.X - wantX; diff < -0.0001 || diff > 0.0001 {
		t.Fatalf("mapped X = %.5f, want %.5f", got.X, wantX)
	}
	if diff := got.Y - wantY; diff < -0.0001 || diff > 0.0001 {
		t.Fatalf("mapped Y = %.5f, want %.5f", got.Y, wantY)
	}

	// Negative-offset monitor left of primary: (-1920, 0) width 1920 inside virtual (-1920..2560).
	guarded.SetDisplayMapping(DisplayMapping{
		VirtualX: -1920,
		VirtualY: 0,
		VirtualW: 4480,
		VirtualH: 1440,
		TargetX:  -1920,
		TargetY:  0,
		TargetW:  1920,
		TargetH:  1080,
	})
	if err := guarded.InjectForPeer(ctx, "p_guest", protocol.InputEvent{
		Kind:    protocol.InputMouseButton,
		Button:  protocol.MouseLeft,
		Pressed: true,
		X:       1.0,
		Y:       1.0,
	}); err != nil {
		t.Fatalf("InjectForPeer(mouse_button) failed: %v", err)
	}
	btn := rec.events[len(rec.events)-1]
	if diff := btn.X - (1920.0 / 4480.0); diff < -0.0001 || diff > 0.0001 {
		t.Fatalf("negative-offset button X = %.5f, want %.5f", btn.X, 1920.0/4480.0)
	}

	// Clearing display mapping restores 1:1 identity coordinates.
	guarded.ClearDisplayMapping()
	if err := guarded.InjectForPeer(ctx, "p_guest", protocol.InputEvent{
		Kind: protocol.InputMouseMove,
		X:    0.25,
		Y:    0.75,
	}); err != nil {
		t.Fatalf("InjectForPeer after ClearDisplayMapping failed: %v", err)
	}
	last := rec.events[len(rec.events)-1]
	if last.X != 0.25 || last.Y != 0.75 {
		t.Fatalf("expected identity coordinates after clear, got (%.3f, %.3f)", last.X, last.Y)
	}
}

type unicodeRecordingInjector struct {
	recordingInjector
	texts []string
}

func (u *unicodeRecordingInjector) InjectText(_ context.Context, text string) error {
	u.mu.Lock()
	u.texts = append(u.texts, text)
	u.mu.Unlock()
	return nil
}

func TestWindowsSet1ScanCodesAndUnicodeTextSteps(t *testing.T) {
	for _, tc := range []struct {
		name     string
		hid      uint16
		scan     uint16
		extended bool
	}{
		{"KeyA", 4, 0x1E, false},
		{"KeyQ", 20, 0x10, false},
		{"KeyZ", 29, 0x2C, false},
		{"Enter", 40, 0x1C, false},
		{"KPEnter", 88, 0x1C, true},
		{"ArrowLeft", 80, 0x4B, true},
		{"ArrowUp", 82, 0x48, true},
		{"Home", 74, 0x47, true},
		{"IntlBackslash", 100, 0x56, false},
		{"LeftShift", 225, 0x2A, false},
		{"RightShift", 229, 0x36, false},
		{"LeftCtrl", 224, 0x1D, false},
		{"RightCtrl", 228, 0x1D, true},
		{"RightAlt_AltGr", 230, 0x38, true},
		{"LeftMeta", 227, 0x5B, true},
	} {
		scan, ext, ok := HIDToWindowsSet1ScanCode(tc.hid)
		if !ok || scan != tc.scan || ext != tc.extended {
			t.Fatalf("%s (HID %d): got (0x%02X, ext=%v, ok=%v), want (0x%02X, ext=%v, ok=true)",
				tc.name, tc.hid, scan, ext, ok, tc.scan, tc.extended)
		}
	}

	// Pause (HID 72) is intentionally omitted from single-word Set-1 so Windows falls back to VK_PAUSE.
	if _, _, ok := HIDToWindowsSet1ScanCode(72); ok {
		t.Fatal("expected HID 72 (Pause) to fall back to VK_PAUSE rather than single-word Set-1")
	}

	// Verify international accented chars, CRLF -> single Enter scan code, tab, and non-BMP emoji surrogate pair.
	steps := TextToWindowsUnicodeSteps("é€\r\n\t😀")
	want := []UnicodeKeyStep{
		{IsScanCode: false, Code: 0x00E9}, // é
		{IsScanCode: false, Code: 0x20AC}, // €
		{IsScanCode: true, Code: 0x1C},    // Enter (CRLF collapsed)
		{IsScanCode: true, Code: 0x0F},    // Tab
		{IsScanCode: false, Code: 0xD83D}, // 😀 high surrogate
		{IsScanCode: false, Code: 0xDE00}, // 😀 low surrogate
	}
	if len(steps) != len(want) {
		t.Fatalf("TextToWindowsUnicodeSteps len = %d, want %d: %+v", len(steps), len(want), steps)
	}
	for i := range want {
		if steps[i] != want[i] {
			t.Fatalf("step[%d] = %+v, want %+v", i, steps[i], want[i])
		}
	}

	// Verify GuardedInjector routes type_text directly to UnicodeTextInjector without dropping non-ASCII.
	ctx := context.Background()
	guard := NewPermissionGuard()
	guard.Grant("p_intl")
	uni := &unicodeRecordingInjector{}
	guarded := NewGuardedInjector(guard, uni)
	if err := guarded.InjectForPeer(ctx, "p_intl", protocol.InputEvent{
		Kind: protocol.InputTypeText,
		Text: "café über 日本語",
	}); err != nil {
		t.Fatalf("InjectForPeer(unicode type_text) failed: %v", err)
	}
	if len(uni.texts) != 1 || uni.texts[0] != "café über 日本語" {
		t.Fatalf("expected direct Unicode delivery, got %#v", uni.texts)
	}
	if len(uni.events) != 0 {
		t.Fatalf("expected no ASCII HID fallback strokes when UnicodeTextInjector is implemented, got %d", len(uni.events))
	}
}

func TestLockedMoveNoticeIsPerExplicitGrant(t *testing.T) {
	guard := NewPermissionGuard()
	now := time.Now()
	if guard.AllowLockedMoveNotice("peer", now) {
		t.Fatal("unknown peer")
	}
	guard.GrantDesktopOnly("peer")
	if guard.AllowLockedMoveNotice("peer", now) {
		t.Fatal("automatic grant")
	}
	guard.Grant("peer")
	guard.Grant("other")
	if !guard.AllowLockedMoveNotice("peer", now) || guard.AllowLockedMoveNotice("peer", now.Add(999*time.Millisecond)) ||
		!guard.AllowLockedMoveNotice("other", now) || !guard.AllowLockedMoveNotice("peer", now.Add(time.Second)) {
		t.Fatal("incorrect per-controller rate limit")
	}
	guard.DropLockedGrant("peer")
	guard.Revoke("other")
	if guard.AllowLockedMoveNotice("peer", now.Add(time.Minute)) || guard.AllowLockedMoveNotice("other", now.Add(time.Minute)) {
		t.Fatal("receipt survived grant loss")
	}
	guard.Grant("peer")
	if !guard.AllowLockedMoveNotice("peer", now.Add(time.Second)) {
		t.Fatal("new grant inherited throttle")
	}
	if err := guard.PanicRevoke(t.Context(), nil); err != nil || guard.AllowLockedMoveNotice("peer", now.Add(time.Minute)) {
		t.Fatal("receipt after panic cut")
	}
}
