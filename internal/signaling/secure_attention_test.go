package signaling

import (
	"context"
	"errors"
	"testing"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

// windowsDesktopFixture models the installed Windows service with an explicit switch.
type windowsDesktopFixture struct {
	secureDesktopFixture
	sas int
}

func (*windowsDesktopFixture) acceptsSource(source capture.SignInSource) bool {
	return source == capture.WindowsSecureDesktop
}
func (*windowsDesktopFixture) requiresExplicitControl()                  {}
func (*windowsDesktopFixture) consoleState(context.Context, bool) string { return consoleDesktop }
func (f *windowsDesktopFixture) fullLease() bool {
	active, mode := f.state()
	return active && mode == lockModeFull
}

func (f *windowsDesktopFixture) sendSecureAttention(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.active || f.mode != lockModeFull {
		return errors.New("this action on the secure desktop requires a full remote unlock lease")
	}
	f.sas++
	return nil
}

func (f *windowsDesktopFixture) sent() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sas
}

func approvedSASController(t *testing.T, s *Server) (string, string) {
	t.Helper()
	room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{Mode: protocol.RoomModeGuestFunnel})
	if err != nil {
		t.Fatal(err)
	}
	peer := joinCredentialFixture(t, s, room, "Controller").Participant.ID
	if _, err = s.manager.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{ParticipantID: peer, GrantInput: true}); err != nil {
		t.Fatal(err)
	}
	return room.ID, peer
}

func TestWindowsLeaseModeFollowsUnlockCapableGrant(t *testing.T) {
	s := NewServer(ServerConfig{})
	f := &windowsDesktopFixture{}
	s.secureDesktop = f
	defer s.Close()
	_, peer := approvedSASController(t, s)
	s.inputGuard.GrantOwnDevice(peer)
	s.refreshSecureDesktopLease()
	if active, _ := f.state(); active {
		t.Fatal("service installation alone authorized the lock screen")
	}
	s.inputGuard.SetRemoteUnlock(true)
	for _, tc := range []struct {
		name  string
		grant func(string)
		want  string
	}{
		{"automatic approval", s.inputGuard.GrantDesktopOnly, ""},
		{"approval by a non-owner", s.inputGuard.GrantRemoteApproved, ""},
		{"owner approval", s.inputGuard.Grant, lockModeFull},
		{"own device", s.inputGuard.GrantOwnDevice, lockModeFull},
	} {
		tc.grant(peer)
		s.refreshSecureDesktopLease()
		if active, mode := f.state(); active != (tc.want != "") || mode != tc.want {
			t.Fatalf("%s: lease active=%v mode=%q, want %q", tc.name, active, mode, tc.want)
		}
	}
	s.inputGuard.Revoke(peer)
	s.refreshSecureDesktopLease()
	if active, _ := f.state(); active {
		t.Fatal("revoked controller kept the lease")
	}
}

func TestSecureAttentionNeedsUnlockCapableGrantAndFullLease(t *testing.T) {
	s := NewServer(ServerConfig{})
	f := &windowsDesktopFixture{}
	s.secureDesktop = f
	defer s.Close()
	roomID, peer := approvedSASController(t, s)
	sas := protocol.InputEvent{Kind: protocol.InputSecureAttention}

	if err := s.handleSecureAttention(t.Context(), roomID, peer, sas); !errors.Is(err, input.ErrPermissionDenied) {
		t.Fatalf("peer without a grant: %v", err)
	}
	s.inputGuard.Grant(peer)
	if err := s.handleSecureAttention(t.Context(), roomID, peer, sas); !errors.Is(err, input.ErrPermissionDenied) {
		t.Fatal("secure attention allowed while disabled")
	}
	s.inputGuard.SetRemoteUnlock(true)
	s.inputGuard.GrantDesktopOnly(peer)
	if err := s.handleSecureAttention(t.Context(), roomID, peer, sas); !errors.Is(err, input.ErrPermissionDenied) {
		t.Fatalf("pointer-only controller sent Ctrl+Alt+Del: %v", err)
	}
	s.inputGuard.GrantRemoteApproved(peer)
	if err := s.handleSecureAttention(t.Context(), roomID, peer, sas); !errors.Is(err, input.ErrPermissionDenied) {
		t.Fatalf("non-owner approval sent Ctrl+Alt+Del: %v", err)
	}
	if f.sent() != 0 {
		t.Fatal("refused requests reached the service")
	}
	s.inputGuard.Grant(peer)
	if err := s.handleSecureAttention(t.Context(), roomID, peer, sas); err != nil {
		t.Fatalf("owner-approved controller: %v", err)
	}
	if f.sent() != 1 {
		t.Fatalf("sent %d times", f.sent())
	}
	if err := s.handleSecureAttention(t.Context(), roomID, peer, protocol.InputEvent{Kind: protocol.InputSecureAttention, HIDCode: input.DefaultPanicHotkey().HIDCode}); err == nil {
		t.Fatal("accepted secure attention with key fields")
	}
	// It is never relayed to another member.
	if err := s.handleBidirectionalInput(t.Context(), roomID, peer, protocol.InputEvent{Kind: protocol.InputSecureAttention, TargetID: "p_member"}, true); !errors.Is(err, input.ErrPermissionDenied) {
		t.Fatalf("relayed secure attention: %v", err)
	}
	if f.sent() != 1 {
		t.Fatal("relay reached the service")
	}
}

func TestSecureAttentionUnavailableWithoutWindowsService(t *testing.T) {
	s := NewServer(ServerConfig{})
	f := &secureDesktopFixture{}
	s.secureDesktop = f
	defer s.Close()
	roomID, peer := approvedSASController(t, s)
	s.inputGuard.Grant(peer)
	if err := s.handleSecureAttention(t.Context(), roomID, peer, protocol.InputEvent{Kind: protocol.InputSecureAttention}); !errors.Is(err, errSecureAttentionUnavailable) {
		t.Fatalf("got %v", err)
	}
	guarded := input.NewGuardedInjector(s.inputGuard, nil)
	if err := guarded.InjectForPeer(t.Context(), peer, protocol.InputEvent{Kind: protocol.InputSecureAttention}); !errors.Is(err, input.ErrPermissionDenied) {
		t.Fatalf("the HID path accepted secure attention: %v", err)
	}
}

type readyWindowsDesktopFixture struct {
	windowsDesktopFixture
	statusCalls int
}

func (f *readyWindowsDesktopFixture) status(context.Context) secureDesktopStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statusCalls++
	return secureDesktopStatus{Platform: "windows", Supported: true, Installed: true, Ready: true}
}

func TestRoomStateAdvertisesSecureAttentionOnlyForReadyWindowsService(t *testing.T) {
	s := NewServer(ServerConfig{})
	s.secureDesktop = &secureDesktopFixture{}
	if s.secureAttentionReady("room") {
		t.Fatal("a host without the Windows service advertised Ctrl+Alt+Del")
	}
	s.Close()

	s = NewServer(ServerConfig{})
	defer s.Close()
	f := &readyWindowsDesktopFixture{}
	s.secureDesktop = f
	roomID, peer := approvedSASController(t, s)
	if snap := s.snapshotRoomShareState(roomID); snap == nil || snap.SecureAttention {
		t.Fatal("advertised Ctrl+Alt+Del while the host screen is not shared")
	}
	s.roomCtrlMu.Lock()
	s.getOrCreateRoomCtrlLocked(roomID).activeSharerID = hostParticipantID
	s.roomCtrlMu.Unlock()
	if snap := s.snapshotRoomShareState(roomID); snap == nil || snap.SecureAttention {
		t.Fatal("advertised Ctrl+Alt+Del with Remote unlock off")
	}
	s.inputGuard.SetRemoteUnlock(true)
	if snap := s.snapshotRoomShareState(roomID); snap == nil || snap.SecureAttention {
		t.Fatal("advertised Ctrl+Alt+Del before owner approval")
	}
	s.inputGuard.Grant(peer)
	snap := s.snapshotRoomShareState(roomID)
	if snap == nil || snap.ActiveSharerID != hostParticipantID || !snap.SecureAttention {
		t.Fatalf("ready Windows host not advertised: %+v", snap)
	}
	s.snapshotRoomShareState(roomID)
	f.mu.Lock()
	calls := f.statusCalls
	f.mu.Unlock()
	if calls != 1 {
		t.Fatalf("service status queried %d times; want a cached answer", calls)
	}
	approvedSASController(t, s)
	if snap := s.snapshotRoomShareState(roomID); snap == nil || snap.SecureAttention {
		t.Fatal("cached service readiness survived a change of audience")
	}
}

type changeDuringAcquire struct {
	windowsDesktopFixture
	change func()
}

func (f *changeDuringAcquire) acquire(ctx context.Context, mode string) error {
	if err := f.windowsDesktopFixture.acquire(ctx, mode); err != nil {
		return err
	}
	f.change()
	return nil
}
func TestSecureAttentionRechecksAfterRefresh(t *testing.T) {
	for _, change := range []string{"room", "guard", "regrant"} {
		s := NewServer(ServerConfig{Injector: noopTestInjector{}})
		defer s.Close()
		rid, id := approvedSASController(t, s)
		s.inputGuard.SetRemoteUnlock(true)
		s.inputGuard.Grant(id)
		f := &changeDuringAcquire{change: func() {
			switch change {
			case "room":
				if _, err := s.manager.SetParticipantInputGrant(rid, id, false); err != nil {
					t.Fatal(err)
				}
			case "guard":
				s.inputGuard.Revoke(id)
			case "regrant":
				s.inputGuard.Revoke(id)
				s.inputGuard.Grant(id)
			}
		}}
		s.secureDesktop = f
		if err := s.handleSecureAttention(t.Context(), rid, id, protocol.InputEvent{Kind: protocol.InputSecureAttention}); !errors.Is(err, input.ErrPermissionDenied) || f.sent() != 0 {
			t.Fatal("stale secure attention reached the service")
		}
	}
}

type observeRelease struct {
	noopTestInjector
	check func()
}

func (o observeRelease) ReleaseAll(context.Context) error { o.check(); return nil }

func TestWindowsRevokeWithdrawsBeforeRelease(t *testing.T) {
	f := &windowsDesktopFixture{}
	checked := false
	s := NewServer(ServerConfig{Injector: observeRelease{check: func() {
		if !checked {
			if active, _ := f.state(); active {
				t.Fatal("full lease survived until input release")
			}
			checked = true
		}
	}}})
	defer s.Close()
	s.secureDesktop = f
	rid, id := approvedSASController(t, s)
	s.inputGuard.SetRemoteUnlock(true)
	s.inputGuard.Grant(id)
	s.refreshSecureDesktopLease()
	if _, mode := f.state(); mode != lockModeFull {
		t.Fatal("missing initial full lease")
	}
	if err := s.setPeerControlGrant(t.Context(), rid, hostParticipantID, id, false); err != nil {
		t.Fatal(err)
	}
	if !checked {
		t.Fatal("missing input release")
	}
}

func TestWindowsSecondViewerStopsPrivateSignIn(t *testing.T) {
	s := NewServer(ServerConfig{})
	defer s.Close()
	f := &windowsDesktopFixture{}
	s.secureDesktop = f
	room, peer := approvedSASController(t, s)
	s.inputGuard.SetRemoteUnlock(true)
	s.inputGuard.GrantOwnDevice(peer)
	s.refreshSecureDesktopLease()
	if !f.fullLease() {
		t.Fatal("missing private lease")
	}
	_, other := approvedSASController(t, s)
	s.inputGuard.GrantDesktopOnly(other)
	s.refreshSecureDesktopLease()
	if active, _ := f.state(); active {
		t.Fatal("shared lock screen while another viewer connected")
	}
	s.inputGuard.Grant(other)
	if err := s.handleSecureAttention(t.Context(), room, peer, protocol.InputEvent{Kind: protocol.InputSecureAttention}); !errors.Is(err, input.ErrPermissionDenied) || f.sent() != 0 {
		t.Fatal("secure attention allowed with two controllers")
	}
	if !s.inputGuard.CanInject(peer) || !s.inputGuard.CanInject(other) {
		t.Fatal("ordinary room permissions changed")
	}
}
