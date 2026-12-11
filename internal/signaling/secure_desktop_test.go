package signaling

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/itsarvinddev/tailassist/internal/capture"
	"github.com/itsarvinddev/tailassist/internal/input"
	"github.com/itsarvinddev/tailassist/internal/protocol"
)

type secureDesktopFixture struct {
	mu         sync.Mutex
	active     bool
	configured int
}

func (f *secureDesktopFixture) status(context.Context) secureDesktopStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return secureDesktopStatus{Supported: true, Active: f.active}
}
func (f *secureDesktopFixture) configure(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.configured++
	return nil
}
func (f *secureDesktopFixture) acquire(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.active = true
	return nil
}
func (f *secureDesktopFixture) revoke(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.active = false
	return nil
}
func (*secureDesktopFixture) wrapInjector(i input.Injector) input.Injector     { return i }
func (*secureDesktopFixture) wrapCapturer(c capture.Capturer) capture.Capturer { return c }
func (*secureDesktopFixture) close() error                                     { return nil }

func TestSecureDesktopInstallationRequiresLocalJSONAndOrigin(t *testing.T) {
	s := NewServer(ServerConfig{})
	f := &secureDesktopFixture{}
	s.secureDesktop = f
	defer s.Close()
	for _, tc := range []struct {
		name, host, remote, origin, contentType, body string
		want                                          int
	}{
		{"remote", "localhost:7443", "203.0.113.2:3000", "", "application/json", `{"action":"install"}`, 403},
		{"cross-origin", "localhost:7443", "127.0.0.1:3000", "https://evil.example", "application/json", `{"action":"install"}`, 403},
		{"dns-rebinding", "evil.example:7443", "127.0.0.1:3000", "http://evil.example:7443", "application/json", `{"action":"install"}`, 403},
		{"plain-form", "localhost:7443", "127.0.0.1:3000", "", "text/plain", `{"action":"install"}`, 415},
		{"extra-fields", "localhost:7443", "127.0.0.1:3000", "", "application/json", `{"action":"install","command":"evil"}`, 400},
		{"unknown", "localhost:7443", "127.0.0.1:3000", "", "application/json", `{"action":"enable-root"}`, 400},
		{"valid", "localhost:7443", "127.0.0.1:3000", "http://localhost:7443", "application/json", `{"action":"install"}`, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "http://"+tc.host+"/api/system/secure-desktop", strings.NewReader(tc.body))
			r.RemoteAddr = tc.remote
			r.Header.Set("Content-Type", tc.contentType)
			r.Header.Set("Origin", tc.origin)
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("got %d: %s", w.Code, w.Body.String())
			}
		})
	}
	if f.configured != 1 {
		t.Fatalf("unauthorized setup executed %d times", f.configured)
	}
	r := httptest.NewRequest("POST", "http://localhost/api/system/secure-desktop", strings.NewReader(`{"action":"install"}`))
	w := httptest.NewRecorder()
	s.GuestHandler().ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("native setup exposed on Funnel")
	}
}

func TestSecureDesktopLeaseFollowsApprovedHostGrantAndPanic(t *testing.T) {
	s := NewServer(ServerConfig{})
	f := &secureDesktopFixture{}
	s.secureDesktop = f
	defer s.Close()
	room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{Mode: protocol.RoomModeGuestFunnel})
	if err != nil {
		t.Fatal(err)
	}
	joined := joinCredentialFixture(t, s, room, "Controller")
	s.inputGuard.Grant(joined.Participant.ID)
	s.refreshSecureDesktopLease()
	if f.active {
		t.Fatal("pending participant acquired a native lease")
	}
	if _, err := s.manager.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{ParticipantID: joined.Participant.ID, GrantInput: true}); err != nil {
		t.Fatal(err)
	}
	s.refreshSecureDesktopLease()
	if !f.active {
		t.Fatal("approved host controller did not acquire native lease")
	}
	s.inputGuard.Revoke(joined.Participant.ID)
	s.refreshSecureDesktopLease()
	if f.active {
		t.Fatal("revoked guard retained native lease")
	}
	s.inputGuard.Grant(joined.Participant.ID)
	s.refreshSecureDesktopLease()
	if err := s.PanicCut(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.active {
		t.Fatal("Panic Cut retained native lease")
	}
	s.refreshSecureDesktopLease()
	if f.active {
		t.Fatal("stale room grant renewed after Panic Cut")
	}
	roomAfter, _ := s.manager.GetRoom(room.ID)
	for _, p := range roomAfter.Participants {
		if p.Role != protocol.RoleHost && p.InputGranted {
			t.Fatal("Panic Cut retained manager grant")
		}
	}
}
