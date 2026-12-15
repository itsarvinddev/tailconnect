package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/signaling"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
)

// No native helper or hardware input. The two receivers and the host's
// permission checks, routing and ordered control channels are real.
type simulatedLockedPointer struct{ spyInjector }

func (s *simulatedLockedPointer) InjectForAuthorizedPeer(_ context.Context, g *input.PermissionGuard, peer string, _, ev protocol.InputEvent) (bool, error) {
	if g == nil || !g.CanInjectLocked(peer) || ev.Kind != protocol.InputMouseMove {
		return false, input.ErrPermissionDenied
	}
	return true, nil
}

func TestLockedPointerReceiptPrivateToController(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	mgr := signaling.NewManager(signaling.ManagerConfig{HostName: "local-fixture"})
	srv := signaling.NewServer(signaling.ServerConfig{
		Manager:   mgr,
		Node:      tailnet.NewLocalDevNode("local-fixture", "127.0.0.1:0"),
		Injector:  &simulatedLockedPointer{},
		EnableRTC: true,
	})
	defer srv.Close()
	host := startDashboard(t, srv)
	defer host.Close()
	guest := httptest.NewServer(srv.GuestHandler())
	defer guest.Close()
	room, err := mgr.CreateRoom(protocol.CreateRoomRequest{Title: "Simulated lock", Mode: protocol.RoomModeGuestFunnel})
	if err != nil {
		t.Fatal(err)
	}
	alice := dialApprovedRTCPeer(t, ctx, host.URL, guest.URL, room, "Controller")
	defer alice.Close()
	bob := dialApprovedRTCPeer(t, ctx, host.URL, guest.URL, room, "Observer")
	defer bob.Close()

	// The second, ordered response on each channel provides a barrier
	// for checking the absence of a preceding private receipt.
	expect := func(peer *rtcPeerHarness, kind string) {
		t.Helper()
		for {
			select {
			case m := <-peer.controlMsgs:
				if m.Kind == "locked_pointer_moved" {
					want := protocol.ControlMessage{Kind: m.Kind, SentAt: m.SentAt}
					if kind != m.Kind || m.SentAt.IsZero() || !reflect.DeepEqual(m, want) {
						t.Fatal("unexpected or non-minimal pointer receipt")
					}
				}
				if m.Kind == kind {
					return
				}
			case <-ctx.Done():
				t.Fatalf("waiting for %s: %v", kind, ctx.Err())
			}
		}
	}
	grant := func(on bool) {
		t.Helper()
		data, _ := json.Marshal(protocol.UpdatePermissionRequest{ParticipantID: alice.participant.ID, GrantInput: on})
		r, err := http.Post(host.URL+"/api/rooms/"+room.ID+"/permissions", "application/json", bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatal(r.StatusCode)
		}
		expect(alice, "permission_update")
	}
	move := func(peer *rtcPeerHarness, kind string) {
		t.Helper()
		if err := peer.inputCh.SendText(`{"kind":"mouse_move","x":0.3,"y":0.6}`); err != nil {
			t.Fatal(err)
		}
		expect(peer, kind)
	}
	grant(true)
	move(alice, "locked_pointer_moved")
	move(bob, "input_denied")
	grant(false)
	move(alice, "input_denied")
}
