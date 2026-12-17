package input

import (
	"context"
	"crypto/rand"
	"errors"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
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

	if err := guarded.InjectForPeer(ctx, "p_guest", ev); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("expected ErrPermissionDenied by default, got %v", err)
	}

	guard.Grant("p_guest")
	guard.Grant("p_peer2")
	if err := guarded.InjectForPeer(ctx, "p_guest", ev); err != nil {
		t.Fatalf("expected injection to succeed after Grant: %v", err)
	}
	if len(rec.events) != 1 {
		t.Fatalf("expected 1 recorded event, got %d", len(rec.events))
	}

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
	for _, tc := range []struct {
		name  string
		hid   uint16
		linux uint16
		win   uint16
		mac   uint16
	}{
		{"A", hidKeyA, 30, 0x41, 0x00},
		{"Enter", hidKeyEnter, 28, 0x0D, 0x24},
		{"Escape", hidKeyEscape, 1, 0x1B, 0x35},
		{"KPEnter", hidKeyKPEnter, 96, 0x0D, 0x4C},
		{"KP1", hidKeyKP1, 79, 0x61, 0x53},
		{"IntlBackslash", hidKeyIntlBackslash, 86, 0xE2, 0x0A},
		{"LeftCtrl", hidKeyLeftCtrl, 29, 0xA2, 0x3B},
	} {
		if got, ok := HIDToLinuxEvdev(tc.hid); !ok || got != tc.linux {
			t.Fatalf("%s: HIDToLinuxEvdev mapping mismatch", tc.name)
		}
		if got, ok := HIDToWindowsVK(tc.hid); !ok || got != tc.win {
			t.Fatalf("%s: HIDToWindowsVK mapping mismatch", tc.name)
		}
		if got, ok := HIDToDarwinKeyCode(tc.hid); !ok || got != tc.mac {
			t.Fatalf("%s: HIDToDarwinKeyCode mapping mismatch", tc.name)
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
	letter := rune('a' + rand.Text()[0]%26)
	sample := string([]rune{unicode.ToUpper(letter), letter, unicode.ToUpper(letter), '\n'})
	if err := guarded.InjectForPeer(ctx, "p_guest", protocol.InputEvent{
		Kind: protocol.InputTypeText,
		Text: sample,
	}); err != nil {
		t.Fatal("text expansion failed")
	}
	if len(rec.events) != 12 {
		t.Fatal("unexpected stroke count")
	}
	if rec.events[0].Kind != protocol.InputKeyDown || rec.events[0].HIDCode != hidKeyLeftShift {
		t.Fatal("missing opening modifier")
	}
	if rec.events[1].Kind != protocol.InputKeyDown || rec.events[1].HIDCode != asciiToHID[letter].code {
		t.Fatal("incorrect letter mapping")
	}
	if last := rec.events[len(rec.events)-1]; last.Kind != protocol.InputKeyUp || last.HIDCode != asciiToHID['\n'].code {
		t.Fatal("missing final release")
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
			t.Fatal("incorrect scan code mapping")
		}
	}

	if _, _, ok := HIDToWindowsSet1ScanCode(hidKeyPause); ok {
		t.Fatal("expected HID 72 (Pause) to fall back to VK_PAUSE rather than single-word Set-1")
	}

	steps := TextToWindowsUnicodeSteps("é€\r\n\t😀")
	want := []UnicodeKeyStep{
		{IsScanCode: false, Code: 0x00E9},
		{IsScanCode: false, Code: 0x20AC},
		{IsScanCode: true, Code: winSet1ScanEnter},
		{IsScanCode: true, Code: winSet1ScanTab},
		{IsScanCode: false, Code: 0xD83D},
		{IsScanCode: false, Code: 0xDE00},
	}
	if len(steps) != len(want) {
		t.Fatal("unexpected Unicode step count")
	}
	for i := range want {
		if steps[i] != want[i] {
			t.Fatal("incorrect Unicode expansion")
		}
	}

	ctx := context.Background()
	guard := NewPermissionGuard()
	guard.Grant("p_intl")
	sample := string(rune(unicode.Han.R16[0].Lo)+rune(rand.Text()[0])) + rand.Text()
	uni := &unicodeRecordingInjector{}
	guarded := NewGuardedInjector(guard, uni)
	if err := guarded.InjectForPeer(ctx, "p_intl", protocol.InputEvent{
		Kind: protocol.InputTypeText,
		Text: sample,
	}); err != nil {
		t.Fatalf("InjectForPeer(unicode type_text) failed: %v", err)
	}
	if len(uni.texts) != 1 || uni.texts[0] != sample {
		t.Fatal("Unicode text did not arrive intact")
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
