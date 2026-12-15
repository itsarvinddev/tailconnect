package signaling

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/itsarvinddev/tailconnect/internal/localowner"
)

func ownerFixture(r *http.Request) *http.Request {
	return r.WithContext(localowner.Assume(r.Context(), true))
}

func TestLoopbackSameUser(t *testing.T) {
	for _, network := range []string{"tcp4", "tcp6"} {
		t.Run(network, func(t *testing.T) {
			addr := "127.0.0.1:0"
			if network == "tcp6" {
				addr = "[::1]:0"
			}
			ln, err := net.Listen(network, addr)
			if err != nil {
				if network == "tcp6" {
					t.Skip("IPv6 loopback unavailable")
				}
				t.Fatal(err)
			}
			defer ln.Close()
			client, err := net.Dial(network, ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			conn, err := ln.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			ctx := withLoopbackOwner(nil)(t.Context(), conn)
			r := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/", nil)
			r.RemoteAddr = conn.RemoteAddr().String()
			s := &Server{}
			if !s.isOwnerRequest(r) {
				t.Fatal("same-user loopback socket not recognized")
			}
			// The same connection keeps its decision without another table lookup.
			client.Close()
			conn.Close()
			if !s.isOwnerRequest(r.Clone(ctx)) {
				t.Fatal("connection decision was not cached")
			}
		})
	}
}

func TestUnverifiedLoopbackIsHostOnly(t *testing.T) {
	s := NewServer(ServerConfig{Injector: noopTestInjector{}})
	defer s.Close()
	s.secureDesktop = &protectedDesktopFixture{}
	rid, id := approvedController(t, s)
	if _, err := s.manager.SetParticipantInputGrant(rid, id, false); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, body string }{
		{"/rooms/" + rid + "/approve", `{"participant_id":"` + id + `","grant_input":true}`},
		{"/rooms/" + rid + "/permissions", `{"participant_id":"` + id + `","grant_input":true}`},
		{"/system/secure-desktop", `{"action":"unlock_on"}`},
		{"/system/secure-desktop", `{"action":"install"}`},
	} {
		r := httptest.NewRequest(http.MethodPost, "http://localhost/api"+tc.path, strings.NewReader(tc.body))
		r.RemoteAddr = "127.0.0.1:4000"
		r.Header.Set("Content-Type", "application/json")
		if host, _ := s.isHostRequest(r); !host || s.isOwnerRequest(r) {
			t.Fatal("unverified connection must be host only")
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "same user account") {
			t.Fatal("owner-only request did not explain local account requirement")
		}
	}
	_, p, _ := s.manager.lookupRoomMember(rid, id)
	if p.InputGranted || s.inputGuard.CanInject(id) || s.inputGuard.RemoteUnlockEnabled() {
		t.Fatal("unverified request changed control")
	}
}

// Another account on this computer reaches the same loopback port. It must not
// be able to borrow this computer's identity through the forwarding routes:
// the remote proxy can reach this engine as itself (and peers as the owner's
// tailnet node), which would turn any local caller into the owner.
func TestForwardingRoutesRefuseOtherLocalAccounts(t *testing.T) {
	s := NewServer(ServerConfig{})
	defer s.Close()
	for _, path := range []string{
		"/api/remote/probe?target=http://127.0.0.1:9",
		"/api/remote/http/127.0.0.1:7443/api/rooms/rm_1/approve",
		"/api/remote/http/100.64.0.1/api/rooms/rm_1/approve",
		"/api/tailcat/proxy/api/health",
	} {
		method := http.MethodPost
		if strings.Contains(path, "probe") || strings.Contains(path, "health") {
			method = http.MethodGet
		}
		req := httptest.NewRequest(method, "http://localhost"+path, strings.NewReader(`{}`))
		req.RemoteAddr = "127.0.0.1:50000"
		req.Header.Set("Content-Type", "application/json")
		for _, r := range []*http.Request{req, req.WithContext(localowner.Assume(req.Context(), false))} {
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, r)
			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "local_owner_required") {
				t.Fatalf("%s from another account = %d %s, want 403 local_owner_required", path, rec.Code, rec.Body.String())
			}
		}
	}
}
