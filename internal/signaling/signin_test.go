package signaling

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

type signInFixture struct {
	secureDesktopFixture
	console string
}

func (*signInFixture) acceptsSource(source capture.SignInSource) bool {
	return source == capture.X11Console
}
func (*signInFixture) requiresExplicitControl()                    {}
func (d *signInFixture) consoleState(context.Context, bool) string { return d.console }
func (d *signInFixture) fullLease() bool {
	active, mode := d.state()
	return active && mode == lockModeFull
}
func (d *signInFixture) status(context.Context) secureDesktopStatus {
	return secureDesktopStatus{Platform: "linux", ConsoleSession: d.console, Supported: true, Ready: d.console != consoleUnknown}
}

func privateSignInFixture(t *testing.T) (*Server, *signInFixture, *spyInjector, string, string) {
	t.Helper()
	inj := &spyInjector{}
	s := NewServer(ServerConfig{Injector: inj, Capturer: &fakeCapturer{}, SettingsDir: t.TempDir()})
	t.Cleanup(func() { s.Close() })
	f := &signInFixture{console: consoleDesktop}
	s.secureDesktop = f
	s.signIn = &signInGate{Injector: inj, controller: f, server: s}
	s.guardedInput = input.NewGuardedInjector(s.inputGuard, s.signIn)
	room, peer := approvedController(t, s)
	s.inputGuard.GrantOwnDevice(peer)
	if err := s.startCapture(protocol.StartCaptureRequest{RoomID: room, TargetFPS: 30}, false); err != nil {
		t.Fatal(err)
	}
	return s, f, inj, room, peer
}

func TestSignInSwitchAndLockedFrames(t *testing.T) {
	s, f, inj, room, peer := privateSignInFixture(t)
	ctx := t.Context()
	key := protocol.InputEvent{Kind: protocol.InputKeyDown, HIDCode: input.DefaultPanicHotkey().HIDCode}
	send := func(allowed bool) {
		t.Helper()
		before, _ := inj.Snapshot()
		err := s.guardedInput.InjectForPeer(ctx, peer, key)
		after, _ := inj.Snapshot()
		if allowed && (err != nil || after != before+1) || !allowed && (!errors.Is(err, input.ErrPermissionDenied) || after != before) {
			t.Fatalf("allowed=%v sent=%d err=%v", allowed, after-before, err)
		}
	}
	send(true)
	f.console = consoleLocked
	send(false)
	if code, _ := postSecureDesktop(t, s, "unlock_on"); code != http.StatusConflict {
		t.Fatal("enabled from locked desktop")
	}
	if s.signIn.allowFrame(room, false, capture.X11Console) {
		t.Fatal("forwarded a locked frame with switch off")
	}
	f.console = consoleDesktop
	if code, st := postSecureDesktop(t, s, "unlock_on"); code != http.StatusOK || !st.RemoteUnlockSupported || !st.RemoteUnlockEnabled {
		t.Fatalf("enable %v %+v", code, st)
	}
	f.console = consoleLocked
	send(false)
	if backend, ready, _ := s.signIn.health(ctx, "linux-uinput", true, ""); backend != "linux-locked-full" || ready {
		t.Fatalf("waiting health %q, ready=%v", backend, ready)
	}
	for _, owner := range []string{"", "another-room"} {
		if s.signIn.allowFrame(owner, false, capture.X11Console) {
			t.Fatal("a different room received the lock screen")
		}
	}
	s.signIn.allowFrame(room, true, capture.OrdinarySource)
	send(false)
	frame := func() {
		opts, _ := s.capturer.(*fakeCapturer).lastStart()
		opts.OnVideoFrame(capture.VideoFrame{SignInSource: capture.X11Console, Data: []byte{1}})
	}
	frame()
	if backend, ready, _ := s.signIn.health(ctx, "linux-uinput", true, ""); backend != "linux-locked-full" || !ready {
		t.Fatalf("live health %q ready=%v", backend, ready)
	}
	send(true)
	if err := s.guardedInput.InjectMapped(ctx, key); !errors.Is(err, input.ErrPermissionDenied) {
		t.Fatal("member input reached sign-in")
	}
	if err := s.guardedInput.InjectForPeer(ctx, peer, protocol.InputEvent{Kind: protocol.InputTypeText, Text: "fixture"}); !errors.Is(err, input.ErrPermissionDenied) {
		t.Fatal("bulk text reached sign-in")
	}
	if _, _, code, _ := s.applyClipboardUpdate(ctx, room, peer, "text/plain", []byte("fixture"), false); code != http.StatusForbidden {
		t.Fatal("clipboard sync available during sign-in")
	}
	s.signIn.mu.Lock()
	// Past the limit: a coarse clock (Windows) can read the elapsed time as
	// exactly maxSignInFrameAge, which still counts as fresh.
	s.signIn.lastFrame = time.Now().Add(-maxSignInFrameAge - time.Millisecond)
	s.signIn.mu.Unlock()
	_, releases := inj.Snapshot()
	s.refreshSecureDesktopLease()
	if _, after := inj.Snapshot(); after != releases+1 {
		t.Fatal("silent capture stall did not release held input")
	}
	send(false)
	frame()
	s.inputGuard.Grant(peer)
	send(false)
	frame()
	send(true)
	if code, st := postSecureDesktop(t, s, "unlock_off"); code != 200 || st.RemoteUnlockEnabled || f.fullLease() {
		t.Fatal("switch did not revoke immediately")
	}
	send(false)
	f.console = consoleUnknown
	send(false)
	f.console = consoleDesktop
	send(true)
}

func TestPrivateSignInStopsWhenAudienceChanges(t *testing.T) {
	s, f, _, room, peer := privateSignInFixture(t)
	if err := s.setRemoteUnlock(true); err != nil {
		t.Fatal(err)
	}
	f.console = consoleLocked
	if !s.signIn.allowFrame(room, false, capture.X11Console) {
		t.Fatal("missing private video")
	}
	s.localShareCount.Add(1)
	if s.signIn.allowFrame(room, false, capture.X11Console) {
		t.Fatal("lock screen shared with external room")
	}
	s.localShareCount.Add(-1)
	_, second := approvedController(t, s)
	s.inputGuard.Grant(second)
	if s.signIn.allowFrame(room, false, capture.X11Console) {
		t.Fatal("another viewer received the lock screen")
	}
	s.refreshSecureDesktopLease()
	if f.fullLease() {
		t.Fatal("kept lease with multiple viewers")
	}
	if !s.dropLockedGrantOnTransportEnd(peer) || s.inputGuard.CanUnlock(peer) || !s.inputGuard.CanInject(peer) {
		t.Fatal("disconnect did not withdraw only locked permission")
	}
}

func TestSignInWindowsFramesRequireSecureSource(t *testing.T) {
	s, _, _, room, peer := privateSignInFixture(t)
	f := &lockedWindowsFixture{}
	s.secureDesktop = f
	s.signIn.controller = f
	if err := s.setRemoteUnlock(true); err != nil {
		t.Fatal(err)
	}
	sas := protocol.InputEvent{Kind: protocol.InputSecureAttention}
	if err := s.handleSecureAttention(t.Context(), room, peer, sas); !errors.Is(err, input.ErrPermissionDenied) || f.sent() != 0 {
		t.Fatal("secure attention reached an unseen protected desktop")
	}
	if s.signIn.allowFrame(room, false, capture.X11Console) || !s.signIn.allowFrame(room, false, capture.WindowsSecureDesktop) {
		t.Fatal("secure frame classification")
	}
	if backend, ready, _ := s.signIn.health(t.Context(), "windows-sendinput", true, ""); backend != "windows-locked-full" || !ready {
		t.Fatalf("%q ready=%v", backend, ready)
	}
	if err := s.handleSecureAttention(t.Context(), room, peer, sas); err != nil || f.sent() != 1 {
		t.Fatal("secure attention not delivered to the private sign-in screen")
	}
	if code, st := postSecureDesktop(t, s, "remove"); code != 200 || st.RemoteUnlockEnabled || f.fullLease() {
		t.Fatal("removing the service left Remote unlock on")
	}
}

type lockedWindowsFixture struct{ windowsDesktopFixture }

func (*lockedWindowsFixture) consoleState(context.Context, bool) string { return consoleLocked }

func TestSignInStatusPrivateToActiveController(t *testing.T) {
	s, f, _, roomID, peer := privateSignInFixture(t)
	room, err := s.manager.GetRoom(roomID)
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.issueParticipantSession(roomID, peer)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.setRemoteUnlock(true); err != nil {
		t.Fatal(err)
	}
	f.console = consoleLocked
	request := func(credential string, want int, ready bool) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+roomID+"/input-status", nil)
		req.RemoteAddr = "203.0.113.10:40000"
		req.Header.Set("X-Room-Token", room.Token)
		req.Header.Set("X-Participant-ID", peer)
		req.Header.Set("X-Participant-Session", credential)
		w := httptest.NewRecorder()
		s.GuestHandler().ServeHTTP(w, req)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status=%d want=%d", w.Code, want)
		}
		var doc map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		if want == 200 && (len(doc) != 2 || doc["input_backend"] != "linux-locked-full" || doc["input_ready"] != ready) {
			t.Fatalf("unexpected input status %+v", doc)
		}
		if want != 200 && doc["input_backend"] != nil {
			t.Fatal("private backend disclosed")
		}
	}
	request("", 403, false)
	request(token, 200, false)
	s.signIn.allowFrame(roomID, false, capture.X11Console)
	request(token, 200, true)
	s.inputGuard.Revoke(peer)
	request(token, 403, false)
}
