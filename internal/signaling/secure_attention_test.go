package signaling

import (
	"context"
	"errors"
	"testing"

	"github.com/itsarvinddev/tailassist/internal/input"
	"github.com/itsarvinddev/tailassist/internal/protocol"
)

// windowsDesktopFixture models the Windows service: no Remote unlock switch,
// lease modes chosen by the server, and a secure attention sender.
type windowsDesktopFixture struct {
	secureDesktopFixture
	sas int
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
	for _, tc := range []struct {
		name  string
		grant func(string)
		want  string
	}{
		{"automatic approval", s.inputGuard.GrantDesktopOnly, lockModePointer},
		{"approval by a non-owner", s.inputGuard.GrantRemoteApproved, lockModePointer},
		{"owner approval", s.inputGuard.Grant, lockModeFull},
		{"own device", s.inputGuard.GrantOwnDevice, lockModeFull},
	} {
		tc.grant(peer)
		s.refreshSecureDesktopLease()
		if active, mode := f.state(); !active || mode != tc.want {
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
	if s.secureAttentionReady() {
		t.Fatal("a host without the Windows service advertised Ctrl+Alt+Del")
	}
	s.Close()

	s = NewServer(ServerConfig{})
	defer s.Close()
	f := &readyWindowsDesktopFixture{}
	s.secureDesktop = f
	roomID, _ := approvedSASController(t, s)
	if snap := s.snapshotRoomShareState(roomID); snap == nil || snap.SecureAttention {
		t.Fatal("advertised Ctrl+Alt+Del while the host screen is not shared")
	}
	s.roomCtrlMu.Lock()
	s.getOrCreateRoomCtrlLocked(roomID).activeSharerID = hostParticipantID
	s.roomCtrlMu.Unlock()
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
		_, other := approvedSASController(t, s)
		s.inputGuard.Grant(id)
		s.inputGuard.Grant(other)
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

func TestWindowsPartialRevokeDowngradesBeforeRelease(t *testing.T) {
	f := &windowsDesktopFixture{}
	checked := false
	s := NewServer(ServerConfig{Injector: observeRelease{check: func() {
		if !checked {
			if active, mode := f.state(); !active || mode != lockModePointer {
				t.Fatal("full lease survived until input release")
			}
			checked = true
		}
	}}})
	defer s.Close()
	s.secureDesktop = f
	rid, id := approvedSASController(t, s)
	_, other := approvedSASController(t, s)
	s.inputGuard.Grant(id)
	s.inputGuard.GrantDesktopOnly(other)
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
