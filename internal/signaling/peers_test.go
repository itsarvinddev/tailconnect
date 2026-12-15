package signaling

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/storage"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
)

type stubWhoIsNode struct {
	*tailnet.LocalDevNode
	login string
}

func (n *stubWhoIsNode) WhoIs(_ context.Context, _ string) (tailnet.WhoIsIdentity, error) {
	if n.login == "" {
		return tailnet.WhoIsIdentity{}, errors.New("whois unavailable")
	}
	return tailnet.WhoIsIdentity{
		LoginName:    n.login,
		DisplayName:  n.login,
		NodeStableID: "nStableTrusted1",
	}, nil
}

func TestPeerNameHintsAcrossRename(t *testing.T) {
	for _, name := range []string{"TailAssist", "TailConnect"} {
		if !isLikelyTailAssistHostname(name, "") || !isLikelyTailAssistHostname("", name+"-1.tail.ts.net.") {
			t.Errorf("expected peer hint for %s", name)
		}
		if isLikelyTailAssistHostname(name+"ed", "other."+name+".ts.net") {
			t.Errorf("partial name %s should not match", name)
		}
	}
}

func TestTrustedTailnetPeerAutoApproveAndRevoke(t *testing.T) {
	store := storage.NewMemoryRepository()
	whoNode := &stubWhoIsNode{
		LocalDevNode: tailnet.NewLocalDevNode("host", "127.0.0.1:7443"),
		login:        "arvind@example.com",
	}
	srv := NewServer(ServerConfig{
		Version: "test-trust",
		Node:    whoNode,
		Store:   store,
	})
	defer func() { _ = srv.Close() }()

	// 1. Host pre-trusts arvind@example.com with unattended remote control enabled.
	createBody, _ := json.Marshal(protocol.UpsertTrustedPeerRequest{
		DisplayName:       "Arvind MacBook",
		TailnetLogin:      "arvind@example.com",
		Trusted:           true,
		AllowInputDefault: true,
	})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/peers", bytes.NewReader(createBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/peers = %d: %s", rec.Code, rec.Body.String())
	}
	var saved protocol.PeerTrustEntry
	_ = json.NewDecoder(rec.Body).Decode(&saved)
	if !saved.Trusted || !saved.AllowInputDefault || saved.TailnetLogin != "arvind@example.com" {
		t.Fatalf("unexpected saved peer: %+v", saved)
	}

	room, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{
		Title: "Own Mac",
		Mode:  protocol.RoomModePrivateTailnet,
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	// 2. Verified WhoIs tailnet peer joins -> auto-approved with remote input granted!
	joinReq, _ := json.Marshal(protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         room.PIN,
		DisplayName: "Arvind MacBook",
		Role:        protocol.RolePeer,
	})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.ID+"/join", bytes.NewReader(joinReq)))
	if rec.Code != http.StatusOK {
		t.Fatalf("trusted peer join = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var joinResp protocol.JoinRoomResponse
	_ = json.NewDecoder(rec.Body).Decode(&joinResp)
	if joinResp.Participant.ApprovalState != protocol.ApprovalApproved {
		t.Fatalf("expected auto-approved state, got %s", joinResp.Participant.ApprovalState)
	}
	if !joinResp.Participant.InputGranted || !srv.inputGuard.CanInject(joinResp.Participant.ID) {
		t.Fatalf("expected auto-granted input for trusted peer, participant=%+v", joinResp.Participant)
	}

	// 3. Anonymous guest (no WhoIs) claiming the same display name MUST stay pending_approval!
	whoNode.login = ""
	guestJoin, _ := json.Marshal(protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         room.PIN,
		DisplayName: "arvind@example.com",
		Role:        protocol.RoleGuest,
	})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.ID+"/join", bytes.NewReader(guestJoin)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("anonymous guest join = %d, want 202 pending", rec.Code)
	}
	var guestResp protocol.JoinRoomResponse
	_ = json.NewDecoder(rec.Body).Decode(&guestResp)
	if guestResp.Participant.ApprovalState != protocol.ApprovalPending || guestResp.Participant.InputGranted {
		t.Fatalf("anonymous guest MUST NOT be auto-approved: %+v", guestResp.Participant)
	}

	// 4. Attempting to mark an unauthenticated guest peer trusted via PATCH returns 422.
	trueVal := true
	badPatch, _ := json.Marshal(protocol.UpdatePeerTrustRequest{Trusted: &trueVal})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPatch, "/api/peers/"+guestResp.Participant.ID, bytes.NewReader(badPatch)))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("PATCH guest peer trusted=true = %d, want 422: %s", rec.Code, rec.Body.String())
	}

	// 5. Revoking trust on the tailnet peer automatically clears AllowInputDefault
	// and forces subsequent joins back through the Host Approval Gate.
	falseVal := false
	revokePatch, _ := json.Marshal(protocol.UpdatePeerTrustRequest{Trusted: &falseVal})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPatch, "/api/peers/"+saved.ID, bytes.NewReader(revokePatch)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH revoke trust = %d: %s", rec.Code, rec.Body.String())
	}
	var revoked protocol.PeerTrustEntry
	_ = json.NewDecoder(rec.Body).Decode(&revoked)
	if revoked.Trusted || revoked.AllowInputDefault {
		t.Fatalf("expected trusted=false and allow_input_default=false after revoke, got %+v", revoked)
	}

	whoNode.login = "arvind@example.com"
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.ID+"/join", bytes.NewReader(joinReq)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("revoked peer rejoin = %d, want 202 pending", rec.Code)
	}

	// 6. DELETE /api/peers/{id} removes the stored peer record cleanly.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/peers/"+saved.ID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/peers = %d: %s", rec.Code, rec.Body.String())
	}
}
