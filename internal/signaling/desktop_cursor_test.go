package signaling

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/overlay"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
)

type cursorSessionFixture struct {
	protectedDesktopFixture
	desktop bool
}

func (f *cursorSessionFixture) desktopCursorAllowed(context.Context) bool { return f.desktop }

type cursorDriver struct {
	overlay.NoopDriver
	effects atomic.Int32
}

func (d *cursorDriver) Send(c overlay.Command) {
	switch c.Kind {
	case "cursor", "remote_pointer", "hud_passthrough":
		d.effects.Add(1)
	}
}

type revokeOnProbe struct {
	protectedDesktopFixture
	onProbe func()
}

func (f *revokeOnProbe) desktopCursorAllowed(context.Context) bool {
	f.onProbe()
	return true
}

func TestDispatchRechecksRoomAfterBlockingProbe(t *testing.T) {
	inj := &recordingLocalInjector{}
	s := NewServer(ServerConfig{Injector: inj})
	defer s.Close()
	rid, id := approvedController(t, s)
	s.inputGuard.Grant(id)
	s.secureDesktop = &revokeOnProbe{onProbe: func() {
		// Recreate a revoked room record with a stale full guard.
		if _, err := s.manager.SetParticipantInputGrant(rid, id, false); err != nil {
			t.Fatal(err)
		}
	}}
	if err := s.handlePeerInputEvent(t.Context(), rid, id, protocol.InputEvent{Kind: protocol.InputMouseMove}); !errors.Is(err, input.ErrPermissionDenied) {
		t.Fatal("dispatched after room permission was withdrawn")
	}
	if events, _ := inj.snapshot(); len(events) != 0 {
		t.Fatal("revoked input reached the injector")
	}
}

func TestGuardMutationUnderRoomLock(t *testing.T) {
	s := NewServer(ServerConfig{})
	defer s.Close()
	rid, id := approvedController(t, s)
	apply := func(peer string) {
		if s.manager.mu.TryLock() {
			s.manager.mu.Unlock()
			t.Fatal("a revoke can overtake the guard update")
		}
		s.inputGuard.Grant(peer)
	}
	if _, err := s.manager.approveParticipant(rid, protocol.ApproveParticipantRequest{ParticipantID: id, GrantInput: true}, apply); err != nil {
		t.Fatal(err)
	}
	if _, err := s.manager.setParticipantInputGrant(rid, id, true, apply); err != nil {
		t.Fatal(err)
	}
	if _, err := s.manager.setParticipantInputGrant(rid, id, false, s.inputGuard.Revoke); err != nil {
		t.Fatal(err)
	}
	if s.inputGuard.CanInject(id) {
		t.Fatal("grant survived revocation")
	}
}

func TestSecureDesktopCursorIsolation(t *testing.T) {
	ctx := t.Context()
	drv := &cursorDriver{}
	ov := overlay.NewManager(drv)
	defer ov.Close()
	inj := &recordingLocalInjector{}
	s := NewServer(ServerConfig{Overlay: ov, Injector: inj})
	defer s.Close()
	session := &cursorSessionFixture{}
	s.secureDesktop = session
	rid, id := approvedController(t, s)
	s.inputGuard.Grant(id)
	ov.SetRemoteControl(true, []string{"peer"}, false)
	ov.UpdateHUDBounds(overlay.HUDRect{Width: 1, Height: 1, Visible: true})
	move := protocol.InputEvent{Kind: protocol.InputMouseMove, X: .2, Y: .3}
	click := protocol.InputEvent{Kind: protocol.InputMouseButton, X: .2, Y: .3, Button: protocol.MouseLeft, Pressed: true}

	// Only the guarded sink can decide on non-desktop input. The fixture
	// records dispatches to this boundary without sending any native input.
	for _, ev := range []protocol.InputEvent{move, click} {
		if err := s.handlePeerInputEvent(ctx, rid, id, ev); err != nil {
			t.Fatal(err)
		}
	}
	if events, _ := inj.snapshot(); len(events) != 2 || drv.effects.Load() != 0 {
		t.Fatalf("guarded dispatches=%d, overlay effects=%d", len(events), drv.effects.Load())
	}
	ov.NotifyLocalMouseActivity()
	if err := s.handlePeerInputEvent(ctx, rid, id, move); err != nil {
		t.Fatal(err)
	}
	if events, _ := inj.snapshot(); len(events) != 2 || drv.effects.Load() != 0 {
		t.Fatal("contested cursor was moved or published while locked")
	}
	r := httptest.NewRequest(http.MethodPost, "http://localhost/api/local/overlay/cursor", strings.NewReader(`{"actor_id":"peer","x":0.2,"y":0.3,"visible":true}`))
	r.RemoteAddr = "127.0.0.1:5000"
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden || drv.effects.Load() != 0 {
		t.Fatal("loopback cursor reached the locked desktop")
	}
	session.desktop = true
	if err := s.handlePeerInputEvent(ctx, rid, id, move); err != nil || drv.effects.Load() != 1 {
		t.Fatalf("desktop dual cursor did not resume: %v", err)
	}
	if events, _ := inj.snapshot(); len(events) != 2 {
		t.Fatal("local pointer lost precedence")
	}
}

func TestSecureDesktopCursorRelayRequiresActiveShareGrant(t *testing.T) {
	ctx := t.Context()
	s, room, peer, _ := newBinaryInputTestServer(t)
	session := &cursorSessionFixture{desktop: true}
	s.secureDesktop = session
	relay := func() error {
		return s.rtc.Router().Route(ctx, room.ID, peer.ID, rtc.ChannelControl,
			[]byte(`{"kind":"remote_cursor","cursor":{"actor_id":"p_host","x":0.2,"y":0.4,"visible":true}}`))
	}
	s.setRoomScreenShare(ctx, room.ID, peer.ID, true, true)
	if err := relay(); !errors.Is(err, input.ErrPermissionDenied) {
		t.Fatalf("ungranted cursor relay: %v", err)
	}
	if err := s.setPeerControlGrant(ctx, room.ID, peer.ID, hostParticipantID, true); err != nil {
		t.Fatal(err)
	}
	if err := relay(); err != nil {
		t.Fatal(err)
	}
	session.desktop = false
	if err := relay(); !errors.Is(err, input.ErrPermissionDenied) {
		t.Fatalf("cursor relay on locked host: %v", err)
	}
	session.desktop = true
	if err := s.setPeerControlGrant(ctx, room.ID, peer.ID, hostParticipantID, false); err != nil {
		t.Fatal(err)
	}
	if err := relay(); !errors.Is(err, input.ErrPermissionDenied) {
		t.Fatalf("revoked cursor relay: %v", err)
	}
}

func TestSecureDesktopCursorBlocksJoinedMemberOverlay(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	drv := &cursorDriver{}
	ov := overlay.NewManager(drv)
	defer ov.Close()
	inj := &recordingLocalInjector{}
	s := NewServer(ServerConfig{Overlay: ov, Injector: inj})
	defer s.Close()
	s.secureDesktop = &cursorSessionFixture{}
	ts := httptest.NewServer(s)
	defer ts.Close()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ts.URL, "http")+"/api/local/input/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	ov.NotifyLocalMouseActivity()
	for _, ev := range []protocol.InputEvent{
		{Kind: protocol.InputMouseMove, X: .4, Y: .5},
		{Kind: protocol.InputMouseButton, Button: protocol.MouseLeft, Pressed: true, X: .4, Y: .5},
		{Kind: protocol.InputReleaseAll},
	} {
		if err := wsjson.Write(ctx, conn, ev); err != nil {
			t.Fatal(err)
		}
	}
	for {
		events, releases := inj.snapshot()
		if releases > 0 {
			if len(events) != 0 || drv.effects.Load() != 0 {
				t.Fatal("locked member dispatched input or returned cursor coordinates")
			}
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("joined member did not process release")
		case <-time.After(time.Millisecond):
		}
	}
}

func TestReleaseOnChannelLossAndViewOnlyApproval(t *testing.T) {
	inj := &recordingLocalInjector{}
	s := NewServer(ServerConfig{Injector: inj})
	defer s.Close()
	rid, id := approvedController(t, s)
	_, other := approvedController(t, s)
	s.inputGuard.Grant(id)
	s.inputGuard.Grant(other)
	if err := s.setPeerControlGrant(t.Context(), rid, hostParticipantID, id, true); err != nil {
		t.Fatal(err)
	}
	if _, count := inj.snapshot(); count != 1 || s.inputGuard.HoldsUnlockGrant(id) {
		t.Fatal("downgrade to ordinary approval left held input")
	}
	s.releaseChannelInput(rid, id, rtc.ChannelInput)
	s.releaseChannelInput(rid, id, rtc.ChannelControl)
	s.releaseChannelInput(rid, id, rtc.ChannelChat)
	if _, count := inj.snapshot(); count != 3 {
		t.Fatal("release must follow loss of either HID channel only")
	}
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"participant_id":"`+id+`"}`))
	r.SetPathValue("id", rid)
	w := httptest.NewRecorder()
	s.handleApproveParticipant(w, r)
	if w.Code != http.StatusOK || s.inputGuard.CanInject(id) || !s.inputGuard.CanInject(other) {
		t.Fatal("incorrect demotion")
	}
	if _, count := inj.snapshot(); count != 4 {
		t.Fatal("demotion failed to release held input")
	}
	s.releaseChannelInput(rid, id, rtc.ChannelControl)
	if _, count := inj.snapshot(); count != 4 {
		t.Fatal("view-only disconnect interrupted another controller")
	}
}
