package signaling

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/storage"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
)

func postSecureDesktop(t *testing.T, s *Server, action string) (int, secureDesktopStatus) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "http://localhost:7443/api/system/secure-desktop", strings.NewReader(`{"action":"`+action+`"}`))
	r = ownerFixture(r)
	r.RemoteAddr = "127.0.0.1:3000"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "http://localhost:7443")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	var status secureDesktopStatus
	_ = json.Unmarshal(w.Body.Bytes(), &status)
	return w.Code, status
}

func approvedController(t *testing.T, s *Server) (string, string) {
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

func TestRemoteUnlockSwitchPersistsAuditsAndReports(t *testing.T) {
	dir := t.TempDir()
	store := storage.NewMemoryRepository()
	s := NewServer(ServerConfig{SettingsDir: dir, Store: store})
	f := &protectedDesktopFixture{}
	s.secureDesktop = f
	defer s.Close()

	r := httptest.NewRequest(http.MethodGet, "http://localhost:7443/api/system/secure-desktop", nil)
	r.RemoteAddr = "127.0.0.1:3000"
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if !strings.Contains(w.Body.String(), `"remote_unlock_enabled":false`) || !strings.Contains(w.Body.String(), `"locked_control":"none"`) {
		t.Fatalf("default status: %s", w.Body.String())
	}
	if code, st := postSecureDesktop(t, s, "unlock_on"); code != 200 || !st.RemoteUnlockEnabled {
		t.Fatalf("unlock_on: %d %+v", code, st)
	}
	raw, err := os.ReadFile(filepath.Join(dir, remoteUnlockFile))
	if err != nil || !strings.Contains(string(raw), `"remote_unlock_enabled":true`) {
		t.Fatalf("not persisted: %s %v", raw, err)
	}
	// Windows does not report Unix permission bits.
	if info, _ := os.Stat(filepath.Join(dir, remoteUnlockFile)); runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("setting file mode %v", info.Mode())
	}
	// A restart restores the switch.
	s2 := NewServer(ServerConfig{SettingsDir: dir})
	defer s2.Close()
	if !s2.inputGuard.RemoteUnlockEnabled() {
		t.Fatal("persisted switch not restored")
	}
	if code, st := postSecureDesktop(t, s, "unlock_off"); code != 200 || st.RemoteUnlockEnabled {
		t.Fatalf("unlock_off: %d %+v", code, st)
	}
	logs, _ := store.RecentAuditLogs(context.Background(), 10)
	var actions []string
	for _, l := range logs {
		actions = append(actions, l.Action)
	}
	joined := strings.Join(actions, ",")
	if !strings.Contains(joined, "secure_desktop.unlock_on") || !strings.Contains(joined, "secure_desktop.unlock_off") {
		t.Fatalf("audit records: %v", actions)
	}

	// Only the local admin may change it, and only on a protected (macOS) host.
	remote := httptest.NewRequest(http.MethodPost, "http://localhost:7443/api/system/secure-desktop", strings.NewReader(`{"action":"unlock_on"}`))
	remote.RemoteAddr = "203.0.113.2:3000"
	remote.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	s.ServeHTTP(w, remote)
	if w.Code != http.StatusForbidden || s.inputGuard.RemoteUnlockEnabled() {
		t.Fatalf("remote caller changed the switch: %d", w.Code)
	}
	plain := NewServer(ServerConfig{})
	plain.secureDesktop = &secureDesktopFixture{}
	defer plain.Close()
	if code, _ := postSecureDesktop(t, plain, "unlock_on"); code != http.StatusNotImplemented || plain.inputGuard.RemoteUnlockEnabled() {
		t.Fatalf("unprotected platform accepted remote unlock: %d", code)
	}
}

func TestRemoteUnlockLeaseModeAndGrantKinds(t *testing.T) {
	s := NewServer(ServerConfig{})
	f := &protectedDesktopFixture{}
	s.secureDesktop = f
	defer s.Close()
	_, peer := approvedController(t, s)

	check := func(label string, wantActive bool, wantMode string) {
		t.Helper()
		s.refreshSecureDesktopLease()
		active, mode := f.state()
		if active != wantActive || (wantActive && mode != wantMode) {
			t.Fatalf("%s: active=%v mode=%q", label, active, mode)
		}
	}
	// Switch off: as today.
	s.inputGuard.GrantOwnDevice(peer)
	check("own device, switch off", false, "")
	s.inputGuard.GrantDesktopOnly(peer)
	check("automatic, switch off", false, "")
	s.inputGuard.Grant(peer)
	check("explicit, switch off", true, lockModePointer)

	// Switch on: full lease for explicit and own-device peers only.
	if err := s.setRemoteUnlock(true); err != nil {
		t.Fatal(err)
	}
	check("explicit, switch on", true, lockModeFull)
	s.inputGuard.GrantDesktopOnly(peer)
	check("automatic, switch on", false, "")
	s.inputGuard.GrantOwnDevice(peer)
	check("own device, switch on", true, lockModeFull)
	// An approval that did not come from the owner keeps its pointer lease
	// with the switch off, but never opens the lock screen with it on.
	s.inputGuard.GrantRemoteApproved(peer)
	check("remote approval, switch on", false, "")
	if s.inputGuard.CanUnlock(peer) || !s.inputGuard.CanInjectLocked(peer) {
		t.Fatal("remote approval may unlock, or lost its pointer grant")
	}
	s.inputGuard.GrantOwnDevice(peer)
	check("own device again", true, lockModeFull)

	// Turning it off mid-session revokes the full lease at once.
	revokes := f.revokes
	if err := s.setRemoteUnlock(false); err != nil {
		t.Fatal(err)
	}
	if active, _ := f.state(); active || f.revokes != revokes+1 || s.inputGuard.CanInjectLocked(peer) {
		t.Fatal("switch-off kept the full lease or own-device locked control")
	}
	if !s.inputGuard.CanInject(peer) {
		t.Fatal("switch-off removed ordinary desktop control")
	}
	// An explicit peer falls back to a pointer lease right away.
	s.inputGuard.Grant(peer)
	if err := s.setRemoteUnlock(true); err != nil {
		t.Fatal(err)
	}
	if err := s.setRemoteUnlock(false); err != nil {
		t.Fatal(err)
	}
	if active, mode := f.state(); !active || mode != lockModePointer {
		t.Fatalf("explicit peer after switch-off: active=%v mode=%q", active, mode)
	}
}

func TestTransportHandoffDropsLockedGrant(t *testing.T) {
	for _, replaceFirst := range []bool{true, false} {
		s := NewServer(ServerConfig{})
		defer s.Close()
		s.secureDesktop = &protectedDesktopFixture{}
		s.inputGuard.SetRemoteUnlock(true)
		rid, id := approvedController(t, s)
		old, next := newWSClient(rid, id, nil, nil), newWSClient(rid, id, nil, nil)
		s.hub.register(old)
		s.inputGuard.GrantOwnDevice(id)
		if replaceFirst {
			s.hub.register(next)
			if s.hub.unregister(old) {
				t.Fatal("old cleanup removed the replacement")
			}
		} else {
			s.hub.unregister(old)
			s.hub.register(next)
			if _, removed := s.hub.leaveIfDisconnected(rid, id); removed {
				t.Fatal("reconnect lost membership")
			}
		}
		if s.inputGuard.CanUnlock(id) || !s.inputGuard.CanInject(id) {
			t.Fatal("handoff must retain only desktop control")
		}
	}
}

// A guest approved with control on the waiting screen swaps sockets when the
// session view opens. Without explicit locked control (Windows, Linux) that
// swap must not take away what the owner just approved.
func TestTransportHandoffKeepsApprovalWithoutExplicitLockedControl(t *testing.T) {
	for _, replaceFirst := range []bool{true, false} {
		s := NewServer(ServerConfig{})
		defer s.Close()
		rid, id := approvedController(t, s)
		old, next := newWSClient(rid, id, nil, nil), newWSClient(rid, id, nil, nil)
		s.hub.register(old)
		s.inputGuard.Grant(id)
		if !s.inputGuard.HoldsUnlockGrant(id) {
			t.Fatal("fixture: the owner's approval was not recorded")
		}
		if replaceFirst {
			s.hub.register(next)
			s.hub.unregister(old)
		} else {
			s.hub.unregister(old)
			s.hub.register(next)
		}
		if !s.inputGuard.HoldsUnlockGrant(id) || !s.inputGuard.CanInject(id) {
			t.Fatalf("handoff (replace first: %v) dropped the owner's approval", replaceFirst)
		}
	}
}

func TestRemoteUnlockReconnectGraceAndPanicCut(t *testing.T) {
	s := NewServer(ServerConfig{})
	f := &protectedDesktopFixture{}
	s.secureDesktop = f
	defer s.Close()
	s.inputGuard.SetRemoteUnlock(true)
	roomID, peer := approvedController(t, s)
	s.inputGuard.GrantOwnDevice(peer)
	s.refreshSecureDesktopLease()
	if active, mode := f.state(); !active || mode != lockModeFull {
		t.Fatal("own device did not get a full lease")
	}
	// Reconnect grace: locked control does not survive; desktop control does.
	if !s.inputGuard.DropLockedGrant(peer) {
		t.Fatal("own-device grant not dropped")
	}
	s.refreshSecureDesktopLease()
	if active, _ := f.state(); active || s.inputGuard.CanInjectLocked(peer) || !s.inputGuard.CanInject(peer) {
		t.Fatal("reconnect grace kept locked control or lost desktop control")
	}
	// Only a fresh verified admission restores it.
	s.inputGuard.GrantOwnDevice(peer)
	s.refreshSecureDesktopLease()
	if err := s.PanicCut(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.refreshSecureDesktopLease()
	if active, _ := f.state(); active || s.inputGuard.CanInject(peer) {
		t.Fatal("Panic Cut kept the full lease or the grant")
	}
	s.removeDepartedParticipant(t.Context(), roomID, peer, "direct_disconnect")
}

func TestDirectAccessOwnDeviceOnlyFromVerifiedLogin(t *testing.T) {
	for _, tc := range []struct {
		name, remote, login string
		ownDevice           bool
	}{
		{"verified own login", "100.64.0.5:4000", ownerLogin, true},
		{"extra configured login", "100.64.0.5:4000", malloryLogin, false},
		{"loopback", "127.0.0.1:4000", "", false},
		{"loopback with login", "127.0.0.1:4000", ownerLogin, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := nodeReturning(tc.login)
			if tc.login == "" {
				node.whoisFn = nil
			}
			s, _ := newAuthzServer(t, node, malloryLogin)
			f := &protectedDesktopFixture{}
			s.secureDesktop = f
			s.inputGuard.SetRemoteUnlock(true)
			req := httptest.NewRequest(http.MethodPost, "/api/direct-remote-access", strings.NewReader(`{"display_name":"Laptop"}`))
			req.RemoteAddr = tc.remote
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("direct access: %d %s", rec.Code, rec.Body.String())
			}
			var res protocol.JoinRoomResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
				t.Fatal(err)
			}
			id := res.Participant.ID
			if !s.inputGuard.CanInject(id) {
				t.Fatal("missing ordinary desktop control")
			}
			if s.inputGuard.CanInjectLocked(id) != tc.ownDevice {
				t.Fatalf("locked control = %v", !tc.ownDevice)
			}
			// With the switch on, an own device takes the full lease at
			// admission, before capture readiness is probed.
			if active, mode := f.state(); active != tc.ownDevice || (active && mode != lockModeFull) {
				t.Fatalf("lease at admission: active=%v mode=%q", active, mode)
			}
			s.inputGuard.SetRemoteUnlock(false)
			if s.inputGuard.CanInjectLocked(id) {
				t.Fatal("own device kept locked control with the switch off")
			}
		})
	}
	// Switch off: an own device is admitted exactly as today.
	s, _ := newAuthzServer(t, nodeReturning(ownerLogin))
	f := &protectedDesktopFixture{}
	s.secureDesktop = f
	req := httptest.NewRequest(http.MethodPost, "/api/direct-remote-access", strings.NewReader(`{}`))
	req.RemoteAddr = "100.64.0.5:4000"
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("direct access: %d", rec.Code)
	}
	if active, _ := f.state(); active {
		t.Fatal("switch off acquired a lease for an own device")
	}
}

var _ tailnet.Node = (*authzNode)(nil)

// Only the owner's own approval can authorize Remote unlock: at the host or
// from the owner's login, not an extra configured administrator login.
func TestExplicitApprovalUnlocksOnlyWhenTheOwnerApproves(t *testing.T) {
	for _, tc := range []struct {
		name, remote, login string
		unlock              bool
	}{
		{"owner at the host", "127.0.0.1:4000", "", true},
		{"owner login", "100.64.0.5:4000", ownerLogin, true},
		{"extra configured login", "100.64.0.5:4000", malloryLogin, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := nodeReturning(tc.login)
			s, _ := newAuthzServer(t, node, malloryLogin)
			s.secureDesktop = &protectedDesktopFixture{}
			s.inputGuard.SetRemoteUnlock(true)
			room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{Mode: protocol.RoomModeGuestFunnel})
			if err != nil {
				t.Fatal(err)
			}
			peer := joinCredentialFixture(t, s, room, "Controller").Participant.ID
			if _, err = s.manager.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{ParticipantID: peer}); err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "http://localhost:7443/api/rooms/"+room.ID+"/permissions",
				strings.NewReader(`{"participant_id":"`+peer+`","grant_input":true}`))
			req.RemoteAddr = tc.remote
			if isLoopbackCaller(req) {
				req = ownerFixture(req)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", "http://localhost:7443")
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("grant: %d %s", rec.Code, rec.Body.String())
			}
			if !s.inputGuard.CanInjectLocked(peer) || s.inputGuard.CanUnlock(peer) != tc.unlock {
				t.Fatalf("unlock right = %v", !tc.unlock)
			}
		})
	}
}

// The lock screen is shown only while every admitted participant may unlock.
func TestLockScreenCaptureBlockedForOnlookers(t *testing.T) {
	s := NewServer(ServerConfig{})
	f := &protectedDesktopFixture{}
	s.secureDesktop = f
	defer s.Close()
	s.inputGuard.SetRemoteUnlock(true)
	roomID, owner := approvedController(t, s)
	s.inputGuard.GrantOwnDevice(owner)
	blocked := func() bool {
		s.refreshSecureDesktopLease()
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.captureBlocked
	}
	if blocked() {
		t.Fatal("capture blocked for the owner alone")
	}
	room, _ := s.manager.GetRoom(roomID)
	guest := joinCredentialFixture(t, s, room, "Viewer").Participant.ID
	if blocked() {
		t.Fatal("a participant who is still waiting for approval cannot receive video")
	}
	if _, err := s.manager.ApproveParticipant(roomID, protocol.ApproveParticipantRequest{ParticipantID: guest}); err != nil {
		t.Fatal(err)
	}
	if !blocked() {
		t.Fatal("a view-only guest could watch the lock screen")
	}
	if active, mode := f.state(); !active || mode != lockModeFull {
		t.Fatal("the owner lost the lease because a guest joined")
	}
	s.removeDepartedParticipant(t.Context(), roomID, guest, "left")
	if blocked() {
		t.Fatal("capture stayed blocked after the guest left")
	}
}

// orderedDesktopFixture records the order of lease and capture decisions.
type orderedDesktopFixture struct {
	protectedDesktopFixture
	events []string
}

func (f *orderedDesktopFixture) note(event string) {
	f.mu.Lock()
	f.events = append(f.events, event)
	f.mu.Unlock()
}
func (f *orderedDesktopFixture) acquire(ctx context.Context, mode string) error {
	f.note("acquire")
	return f.protectedDesktopFixture.acquire(ctx, mode)
}
func (f *orderedDesktopFixture) revoke(ctx context.Context) error {
	f.note("revoke")
	return f.protectedDesktopFixture.revoke(ctx)
}
func (f *orderedDesktopFixture) blockLockedCapture(ctx context.Context, blocked bool) {
	f.note("capture")
	f.protectedDesktopFixture.blockLockedCapture(ctx, blocked)
}

// Capture is decided before a lease opens it, and only after a revocation.
func TestLeaseAndCaptureDecisionOrder(t *testing.T) {
	s := NewServer(ServerConfig{})
	f := &orderedDesktopFixture{}
	s.secureDesktop = f
	defer s.Close()
	s.inputGuard.SetRemoteUnlock(true)
	_, owner := approvedController(t, s)
	s.inputGuard.GrantOwnDevice(owner)
	last := func() string {
		f.mu.Lock()
		f.events = nil
		f.mu.Unlock()
		s.refreshSecureDesktopLease()
		f.mu.Lock()
		defer f.mu.Unlock()
		return strings.Join(f.events, ",")
	}
	if got := last(); got != "capture,acquire" {
		t.Fatalf("allowed order: %s", got)
	}
	s.inputGuard.Revoke(owner)
	if got := last(); got != "revoke,capture" {
		t.Fatalf("revoked order: %s", got)
	}
}

// A host administrator who is not the owner, and the people in another
// host's room this computer shares into, receive the same capture.
func TestLockScreenCaptureBlockedForOtherWatchers(t *testing.T) {
	s := NewServer(ServerConfig{})
	f := &protectedDesktopFixture{}
	s.secureDesktop = f
	defer s.Close()
	s.inputGuard.SetRemoteUnlock(true)
	roomID, owner := approvedController(t, s)
	s.inputGuard.GrantOwnDevice(owner)
	blocked := func() bool {
		s.refreshSecureDesktopLease()
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.captureBlocked
	}
	ownerHost := newWSClient(roomID, hostParticipantID, nil, nil)
	s.hub.register(ownerHost)
	if blocked() {
		t.Fatal("the owner's own host page blocked capture")
	}
	admin := newWSClient(roomID, hostParticipantID, nil, nil)
	admin.nonOwnerHost = true
	s.hub.register(admin)
	if !blocked() {
		t.Fatal("a remote administrator could watch the lock screen")
	}
	if active, mode := f.state(); !active || mode != lockModeFull {
		t.Fatal("the owner lost the lease because an administrator connected")
	}
	s.hub.unregister(admin)
	if blocked() {
		t.Fatal("capture stayed blocked after the administrator left")
	}
	s.localShareCount.Add(1)
	if !blocked() {
		t.Fatal("the lock screen could be published into another room")
	}
	s.localShareCount.Add(-1)
	if blocked() {
		t.Fatal("capture stayed blocked after the publication ended")
	}
}

// By the time an approval is answered, capture of the lock screen has been
// decided for the new roster, without waiting for the periodic refresh. (The
// order against the participant's own notification is not observable here.)
func TestApprovalBlocksLockScreenCapture(t *testing.T) {
	s, _ := newAuthzServer(t, nodeReturning(""))
	f := &protectedDesktopFixture{}
	s.secureDesktop = f
	s.inputGuard.SetRemoteUnlock(true)
	roomID, owner := approvedController(t, s)
	s.inputGuard.GrantOwnDevice(owner)
	s.refreshSecureDesktopLease()
	room, _ := s.manager.GetRoom(roomID)
	guest := joinCredentialFixture(t, s, room, "Viewer").Participant.ID
	req := httptest.NewRequest(http.MethodPost, "http://localhost:7443/api/rooms/"+roomID+"/approve",
		strings.NewReader(`{"participant_id":"`+guest+`"}`))
	req.RemoteAddr = "127.0.0.1:4000"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://localhost:7443")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body.String())
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.captureBlocked {
		t.Fatal("the lock screen was still captured after a guest was approved")
	}
}

// A later grant must never elevate an impersonating transport.
func TestAdministratorCannotStandInForUnlockParticipant(t *testing.T) {
	for _, tc := range []struct {
		name, login string
		ownDevice   bool
		allowed     bool
	}{
		{"administrator, unlock participant", malloryLogin, true, false},
		{"administrator, ordinary participant", malloryLogin, false, false},
		{"owner, unlock participant", ownerLogin, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newAuthzServer(t, nodeReturning(tc.login), malloryLogin)
			s.secureDesktop = &protectedDesktopFixture{}
			roomID, peer := approvedController(t, s)
			if tc.ownDevice {
				// The switch does not matter: it could be turned on later.
				s.inputGuard.GrantOwnDevice(peer)
			} else {
				s.inputGuard.GrantDesktopOnly(peer)
			}
			req := httptest.NewRequest(http.MethodGet, "http://authz-host:7443/api/rooms/"+roomID+"/ws", nil)
			req.RemoteAddr = "100.64.0.5:4000"
			rec := httptest.NewRecorder()
			if got := s.requireParticipantSession(rec, req, roomID, peer); got != tc.allowed {
				t.Fatalf("allowed = %v (%d)", got, rec.Code)
			}
		})
	}
}

// A direct admission whose viewer never connects is removed, with its
// control grant; one that connected is left alone.
func TestAbandonedDirectAdmissionIsRemoved(t *testing.T) {
	previous := unlockConnectGrace
	unlockConnectGrace = 30 * time.Millisecond
	defer func() { unlockConnectGrace = previous }()
	admit := func(s *Server) protocol.JoinRoomResponse {
		req := httptest.NewRequest(http.MethodPost, "/api/direct-remote-access", strings.NewReader(`{"display_name":"Laptop"}`))
		req.RemoteAddr = "100.64.0.5:4000"
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("direct access: %d %s", rec.Code, rec.Body.String())
		}
		var res protocol.JoinRoomResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatal(err)
		}
		return res
	}
	// The switch is off: the cleanup does not depend on Remote unlock.
	s, _ := newAuthzServer(t, nodeReturning(ownerLogin))
	s.secureDesktop = &protectedDesktopFixture{}
	connected := admit(s)
	s.hub.register(newWSClient(connected.RoomID, connected.Participant.ID, nil, nil))
	abandoned := admit(s)
	deadline := time.Now().Add(2 * time.Second)
	for s.inputGuard.CanInject(abandoned.Participant.ID) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if s.inputGuard.CanInject(abandoned.Participant.ID) {
		t.Fatal("an unconnected admission kept its control grant")
	}
	time.Sleep(60 * time.Millisecond)
	room, err := s.manager.GetRoom(connected.RoomID)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, p := range room.Participants {
		ids[p.ID] = true
	}
	if ids[abandoned.Participant.ID] || !ids[connected.Participant.ID] || !s.inputGuard.CanInject(connected.Participant.ID) {
		t.Fatalf("roster after cleanup: %v", ids)
	}
}

// recoveringCapturer has a session whose stream is restarting.
type recoveringCapturer struct{ keyframeCountingCapturer }

func (*recoveringCapturer) HasSession() bool { return true }
func (*recoveringCapturer) Capabilities(context.Context) capture.CaptureCapabilities {
	return capture.CaptureCapabilities{Backend: "test-recovering"}
}

// A second admission while the stream is recovering must not report the
// host's share as stopped: that would revoke every controller in the room.
func TestDirectAdmissionKeepsRecoveringShare(t *testing.T) {
	s, _ := newAuthzServer(t, nodeReturning(ownerLogin))
	s.secureDesktop = &protectedDesktopFixture{}
	capturer := &recoveringCapturer{}
	capturer.running.Store(true)
	s.capturer = capturer
	admit := func() protocol.JoinRoomResponse {
		req := httptest.NewRequest(http.MethodPost, "/api/direct-remote-access", strings.NewReader(`{"display_name":"Laptop"}`))
		req.RemoteAddr = "100.64.0.5:4000"
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("direct access: %d %s", rec.Code, rec.Body.String())
		}
		var res protocol.JoinRoomResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatal(err)
		}
		return res
	}
	first := admit()
	s.hub.register(newWSClient(first.RoomID, first.Participant.ID, nil, nil))
	if !s.inputGuard.CanInject(first.Participant.ID) {
		t.Fatal("first controller has no grant")
	}
	capturer.running.Store(false)
	admit()
	if !s.inputGuard.CanInject(first.Participant.ID) {
		t.Fatal("a second admission revoked the first controller")
	}
}
