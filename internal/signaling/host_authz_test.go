package signaling

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
	"github.com/itsarvinddev/tailconnect/internal/storage"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
)

const (
	ownerLogin   = "owner@example.com"
	malloryLogin = "mallory@example.com"
)

// authzNode overrides identity resolution while reusing the LocalDevNode
// transport methods.
type authzNode struct {
	*tailnet.LocalDevNode
	status  tailnet.NodeStatus
	whoisFn func(ctx context.Context, addr string) (tailnet.WhoIsIdentity, error)
}

func (n *authzNode) WhoIs(ctx context.Context, addr string) (tailnet.WhoIsIdentity, error) {
	if n.whoisFn == nil {
		return tailnet.WhoIsIdentity{}, errors.New("whoIs unavailable")
	}
	return n.whoisFn(ctx, addr)
}

func (n *authzNode) Status() tailnet.NodeStatus { return n.status }

func nodeReturning(login string) *authzNode {
	return &authzNode{
		LocalDevNode: tailnet.NewLocalDevNode("authz-host", "127.0.0.1:7443"),
		status:       tailnet.NodeStatus{Mode: "tailnet", SelfLogin: ownerLogin, Ready: true},
		whoisFn: func(context.Context, string) (tailnet.WhoIsIdentity, error) {
			return tailnet.WhoIsIdentity{LoginName: login, NodeStableID: "node-1"}, nil
		},
	}
}

func newAuthzServer(t *testing.T, node tailnet.Node, hostLogins ...string) (*Server, *storage.MemoryRepository) {
	t.Helper()
	store := storage.NewMemoryRepository()
	srv := NewServer(ServerConfig{
		Version:    "0.1.0-test",
		Manager:    NewManager(ManagerConfig{HostName: "authz-host"}),
		Node:       node,
		Store:      store,
		HostLogins: hostLogins,
	})
	t.Cleanup(func() { _ = srv.Close() })
	return srv, store
}

func call(srv *Server, method, path, remote string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.RemoteAddr = remote
	rec := httptest.NewRecorder()
	srv.PeerHandler(srv).ServeHTTP(rec, req)
	return rec
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body protocol.ErrorResponse
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		return ""
	}
	return body.Code
}

func hasAudit(store *storage.MemoryRepository, action string) bool {
	logs, err := store.RecentAuditLogs(context.Background(), 50)
	if err != nil {
		return false
	}
	for _, entry := range logs {
		if entry.Action == action {
			return true
		}
	}
	return false
}

func TestPeerHandlerAllowsLoopbackHostRoutes(t *testing.T) {
	srv, _ := newAuthzServer(t, nodeReturning(malloryLogin))

	for _, path := range []string{"/api/rooms", "/api/audit", "/api/peers", "/api/tailnet/status", "/api/capture/status", "/api/system/readiness", "/api/system/update"} {
		rec := call(srv, http.MethodGet, path, "127.0.0.1:51234")
		if rec.Code == http.StatusForbidden {
			t.Fatalf("GET %s from loopback = 403 (%s), want host access", path, rec.Body.String())
		}
	}

	rec := call(srv, http.MethodPost, "/api/input/panic", "[::1]:51234")
	if rec.Code == http.StatusForbidden {
		t.Fatalf("POST /api/input/panic from IPv6 loopback = 403, want host access")
	}
}

func TestPeerHandlerDeniesHostRoutesForTailnetPeers(t *testing.T) {
	srv, store := newAuthzServer(t, nodeReturning(malloryLogin))

	cases := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/rooms"},
		{http.MethodPost, "/api/rooms"},
		{http.MethodPost, "/api/rooms/rm_1/approve"},
		{http.MethodPost, "/api/rooms/rm_1/permissions"},
		{http.MethodPost, "/api/input/panic"},
		{http.MethodPost, "/api/capture/start"},
		{http.MethodGet, "/api/audit"},
		{http.MethodGet, "/api/peers"},
		{http.MethodPost, "/api/peers"},
		{http.MethodPatch, "/api/peers/tailnet:alice@example.com"},
		{http.MethodDelete, "/api/peers/tailnet:alice@example.com"},
		{http.MethodGet, "/api/system/readiness"},
		{http.MethodGet, "/api/system/update"},
		{http.MethodPost, "/api/audio/models/deepfilternet3/install"},
		{http.MethodDelete, "/api/audio/models/deepfilternet3"},
		{http.MethodPatch, "/api/settings/telemetry"},
		{http.MethodGet, "/api/clipboard"},
		{http.MethodPost, "/api/tailnet/funnel"},
	}

	for _, tc := range cases {
		rec := call(srv, tc.method, tc.path, "100.64.0.9:44321")
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s from tailnet peer = %d, want 403", tc.method, tc.path, rec.Code)
		}
		if code := errorCode(t, rec); code != "host_only" {
			t.Fatalf("%s %s error code = %q, want host_only", tc.method, tc.path, code)
		}
	}

	if !hasAudit(store, "host_access_denied") {
		t.Fatal("expected a host_access_denied audit entry")
	}
}

func TestPeerHandlerDenialDoesNotLeakQuerySecrets(t *testing.T) {
	srv, store := newAuthzServer(t, nodeReturning(malloryLogin))

	rec := call(srv, http.MethodGet, "/api/rooms?token=super-secret&pin=123456", "100.64.0.9:44321")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec.Code)
	}

	logs, err := store.RecentAuditLogs(context.Background(), 10)
	if err != nil {
		t.Fatalf("read audit logs: %v", err)
	}
	for _, entry := range logs {
		if entry.Action != "host_access_denied" {
			continue
		}
		if strings.Contains(entry.DetailJSON, "super-secret") || strings.Contains(entry.DetailJSON, "123456") {
			t.Fatalf("audit detail leaked query secrets: %s", entry.DetailJSON)
		}
	}
}

func TestPeerHandlerAllowsVerifiedHostLogins(t *testing.T) {
	selfSrv, _ := newAuthzServer(t, nodeReturning(ownerLogin))
	if rec := call(selfSrv, http.MethodGet, "/api/rooms", "100.64.0.9:44321"); rec.Code == http.StatusForbidden {
		t.Fatalf("node's own login was denied host access: %s", rec.Body.String())
	}

	allowSrv, _ := newAuthzServer(t, nodeReturning(malloryLogin), "Mallory@Example.com")
	if rec := call(allowSrv, http.MethodGet, "/api/rooms", "100.64.0.9:44321"); rec.Code == http.StatusForbidden {
		t.Fatalf("configured host login was denied host access: %s", rec.Body.String())
	}
}

func TestPeerHandlerAllowsTheNodesOwnTailnetAddress(t *testing.T) {
	node := nodeReturning(malloryLogin)
	node.status.TailnetIPs = []string{"100.64.0.1", "fd7a:115c:a1e0::1"}
	srv, _ := newAuthzServer(t, node)

	// The host's own browser reaches the tailnet listener from the node's own
	// address; WhoIs may not resolve that back to a peer identity.
	for _, remote := range []string{"100.64.0.1:51234", "[fd7a:115c:a1e0::1]:51234"} {
		if rec := call(srv, http.MethodGet, "/api/rooms", remote); rec.Code == http.StatusForbidden {
			t.Fatalf("host access from own tailnet address %s was denied: %s", remote, rec.Body.String())
		}
	}

	// A different address on the same tailnet is still just a peer.
	if rec := call(srv, http.MethodGet, "/api/rooms", "100.64.0.2:51234"); rec.Code != http.StatusForbidden {
		t.Fatalf("peer address = %d, want 403", rec.Code)
	}
}

func TestPeerHandlerDeniesWhenIdentityCannotBeResolved(t *testing.T) {
	failing := &authzNode{
		LocalDevNode: tailnet.NewLocalDevNode("authz-host", "127.0.0.1:7443"),
		status:       tailnet.NodeStatus{Mode: "tailnet", SelfLogin: ownerLogin},
		whoisFn: func(context.Context, string) (tailnet.WhoIsIdentity, error) {
			return tailnet.WhoIsIdentity{}, errors.New("not a tailnet peer")
		},
	}
	srv, _ := newAuthzServer(t, failing)
	if rec := call(srv, http.MethodGet, "/api/rooms", "203.0.113.7:44321"); rec.Code != http.StatusForbidden {
		t.Fatalf("WhoIs failure = %d, want 403", rec.Code)
	}

	// An empty login name must never be treated as a match.
	blank := nodeReturning("")
	blankSrv, _ := newAuthzServer(t, blank)
	if rec := call(blankSrv, http.MethodGet, "/api/rooms", "100.64.0.9:44321"); rec.Code != http.StatusForbidden {
		t.Fatalf("empty WhoIs login = %d, want 403", rec.Code)
	}

	// No node at all (should not happen in production) fails closed for peers.
	nilSrv, _ := newAuthzServer(t, nil)
	if rec := call(nilSrv, http.MethodGet, "/api/rooms", "100.64.0.9:44321"); rec.Code != http.StatusForbidden {
		t.Fatalf("nil node = %d, want 403", rec.Code)
	}
	if rec := call(nilSrv, http.MethodGet, "/api/rooms", "127.0.0.1:1234"); rec.Code == http.StatusForbidden {
		t.Fatal("loopback must still be allowed without a node")
	}
}

func TestPeerHandlerKeepsGuestRoutesReachable(t *testing.T) {
	srv, _ := newAuthzServer(t, nodeReturning(malloryLogin))

	if rec := call(srv, http.MethodGet, "/api/health", "100.64.0.9:44321"); rec.Code != http.StatusOK {
		t.Fatalf("GET /api/health for a peer = %d, want 200", rec.Code)
	}

	room, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{
		Title: "Peer Room",
		Mode:  protocol.RoomModePrivateTailnet,
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	rec := call(srv, http.MethodPost, "/api/rooms/"+room.ID+"/join", "100.64.0.9:44321")
	if code := errorCode(t, rec); code == "host_only" {
		t.Fatalf("join was blocked as host-only: %s", rec.Body.String())
	}

	// Room-scoped collaboration routes stay reachable for peers.
	if rec := call(srv, http.MethodGet, "/api/rooms/"+room.ID+"/chat", "100.64.0.9:44321"); rec.Code == http.StatusForbidden {
		if code := errorCode(t, rec); code == "host_only" {
			t.Fatal("room chat was blocked as host-only")
		}
	}
}

func TestPeerHandlerPassesThroughNonAPIPaths(t *testing.T) {
	srv, _ := newAuthzServer(t, nodeReturning(malloryLogin))
	sentinel := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})

	req := httptest.NewRequest(http.MethodGet, "/assets/index.js", nil)
	req.RemoteAddr = "100.64.0.9:44321"
	rec := httptest.NewRecorder()
	srv.PeerHandler(sentinel).ServeHTTP(rec, req)

	if rec.Code != http.StatusTeapot {
		t.Fatalf("static path = %d, want the wrapped handler's 418", rec.Code)
	}
}

func wsRequest(t *testing.T, srv *Server, room protocol.Room, participantID, remote string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet,
		"/api/rooms/"+room.ID+"/ws?participant_id="+participantID+"&token="+room.Token, nil)
	req.RemoteAddr = remote
	if canonicalActorID(participantID) != hostParticipantID {
		token, err := srv.issueParticipantSession(room.ID, participantID)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Participant-Session", token)
	}
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Connection", "Upgrade")
	rec := httptest.NewRecorder()
	srv.PeerHandler(srv).ServeHTTP(rec, req)
	return rec
}

func TestRoomWSRejectsHostIdentitiesFromPeers(t *testing.T) {
	srv, store := newAuthzServer(t, nodeReturning(malloryLogin))
	room, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{
		Title: "WS Room",
		Mode:  protocol.RoomModePrivateTailnet,
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	for _, id := range []string{hostParticipantID, rtc.HostScreenPublisherID} {
		rec := wsRequest(t, srv, room, id, "100.64.0.9:44321")
		if rec.Code != http.StatusForbidden {
			t.Fatalf("WS as %s from a peer = %d, want 403", id, rec.Code)
		}
		if code := errorCode(t, rec); code != "host_identity_required" {
			t.Fatalf("WS as %s error code = %q, want host_identity_required", id, code)
		}
	}

	if !hasAudit(store, "host_ws_denied") {
		t.Fatal("expected a host_ws_denied audit entry")
	}
}

func TestRoomWSAllowsHostIdentityFromLoopback(t *testing.T) {
	srv, _ := newAuthzServer(t, nodeReturning(malloryLogin))
	room, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{
		Title: "WS Room",
		Mode:  protocol.RoomModePrivateTailnet,
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	rec := wsRequest(t, srv, room, hostParticipantID, "127.0.0.1:51234")
	if rec.Code == http.StatusForbidden {
		t.Fatalf("WS as p_host from loopback = 403 (%s), want the upgrade to proceed", rec.Body.String())
	}
}

func TestRoomWSAllowsPeerParticipants(t *testing.T) {
	srv, _ := newAuthzServer(t, nodeReturning(malloryLogin))
	room, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{
		Title: "WS Room",
		Mode:  protocol.RoomModePrivateTailnet,
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	participant, err := srv.manager.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         room.PIN,
		DisplayName: "Mallory",
	}, malloryLogin)
	if err != nil {
		t.Fatalf("RequestJoin: %v", err)
	}
	if _, err := srv.manager.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{
		ParticipantID: participant.ID,
	}); err != nil {
		t.Fatalf("ApproveParticipant: %v", err)
	}

	rec := wsRequest(t, srv, room, participant.ID, "100.64.0.9:44321")
	if rec.Code == http.StatusForbidden {
		t.Fatalf("WS as an approved peer participant = 403 (%s)", rec.Body.String())
	}
}
