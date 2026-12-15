package signaling

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
)

func sessionQuery(t *testing.T, s *Server, roomID, participantID string) string {
	t.Helper()
	token, err := s.issueParticipantSession(roomID, participantID)
	if err != nil {
		t.Fatal(err)
	}
	return "&session_token=" + token
}

func TestUnboundParticipantCannotOpenTransport(t *testing.T) {
	s, _ := newAuthzServer(t, nodeReturning(""))
	roomID, peer := approvedController(t, s)
	s.forgetParticipantSession(roomID, peer)
	room, _ := s.manager.GetRoom(roomID)
	r := participantRequest(room, peer, "")
	r.Header.Set("Upgrade", "websocket")
	w := httptest.NewRecorder()
	s.handleRoomWS(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatal("transport accepted an unbound identity")
	}
}

func joinCredentialFixture(t *testing.T, s *Server, room protocol.Room, name string) protocol.JoinRoomResponse {
	t.Helper()
	body, _ := json.Marshal(protocol.JoinRoomRequest{Token: room.Token, PIN: room.PIN, DisplayName: name, Role: protocol.RoleGuest})
	r := httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.ID+"/join", bytes.NewReader(body))
	r.SetPathValue("id", room.ID)
	r.RemoteAddr = "203.0.113.10:40000"
	w := httptest.NewRecorder()
	s.handleJoinRoom(w, r)
	if w.Code != http.StatusAccepted {
		t.Fatalf("join %s: %d %s", name, w.Code, w.Body.String())
	}
	var joined protocol.JoinRoomResponse
	if err := json.Unmarshal(w.Body.Bytes(), &joined); err != nil {
		t.Fatal(err)
	}
	if len(joined.SessionToken) != 43 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("join did not return a private session credential")
	}
	return joined
}

func participantRequest(room protocol.Room, pid, session string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.ID+"/clipboard?token="+room.Token+"&participant_id="+pid+"&session_token="+session, nil)
	r.SetPathValue("id", room.ID)
	r.RemoteAddr = "203.0.113.11:40001"
	return r
}

func TestHTTPJoinSessionCredentialPreventsParticipantImpersonation(t *testing.T) {
	s := clipboardTestServer(t, &richClipboardFixture{})
	room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{Title: "Bound participants", Mode: protocol.RoomModeGuestFunnel})
	if err != nil {
		t.Fatal(err)
	}
	controller := joinCredentialFixture(t, s, room, "Controller")
	observer := joinCredentialFixture(t, s, room, "Observer")
	if controller.SessionToken == observer.SessionToken {
		t.Fatal("participants share a session credential")
	}
	if _, err := s.manager.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{ParticipantID: controller.Participant.ID, GrantInput: true}); err != nil {
		t.Fatal(err)
	}
	s.inputGuard.Grant(controller.Participant.ID)
	if _, err := s.manager.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{ParticipantID: observer.Participant.ID}); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"", room.Token, observer.SessionToken, strings.Repeat("a", 43)} {
		r := participantRequest(room, controller.Participant.ID, secret)
		w := httptest.NewRecorder()
		s.handleGuestRoomClipboardGet(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("impersonated controller with shared room info: %d %s", w.Code, w.Body.String())
		}
	}
	r := participantRequest(room, controller.Participant.ID, controller.SessionToken)
	w := httptest.NewRecorder()
	s.handleGuestRoomClipboardGet(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("valid participant credential rejected: %d %s", w.Code, w.Body.String())
	}
	r = participantRequest(room, controller.Participant.ID, "")
	r.Header.Set("X-Participant-Session", controller.SessionToken)
	w = httptest.NewRecorder()
	s.handleGuestRoomClipboardGet(w, r)
	if w.Code != http.StatusOK {
		t.Fatal("participant session header rejected")
	}
	// Credentials never enter public room or participant presence snapshots.
	rooms, _ := json.Marshal(s.manager.ListRooms())
	if bytes.Contains(rooms, []byte(controller.SessionToken)) || bytes.Contains(rooms, []byte("session_token")) {
		t.Fatal("session credential leaked in room presence")
	}
	// Publisher aliases authenticate as their owner, using that owner's secret.
	r = participantRequest(room, rtc.PeerScreenPublisherPrefix+controller.Participant.ID, controller.SessionToken)
	w = httptest.NewRecorder()
	if !s.requireParticipantSession(w, r, room.ID, rtc.PeerScreenPublisherPrefix+controller.Participant.ID) {
		t.Fatal("owner credential rejected for native publisher")
	}
	for _, pid := range []string{controller.Participant.ID, rtc.PeerScreenPublisherPrefix + controller.Participant.ID} {
		r = participantRequest(room, pid, observer.SessionToken)
		r.Header.Set("Upgrade", "websocket")
		w = httptest.NewRecorder()
		s.handleRoomWS(w, r)
		if w.Code != http.StatusForbidden || !bytes.Contains(w.Body.Bytes(), []byte("invalid_session_token")) {
			t.Fatalf("WebSocket identity could be impersonated: %d %s", w.Code, w.Body.String())
		}
	}
}

func TestParticipantCredentialBindingSurvivesRevokeAndReapprove(t *testing.T) {
	s := clipboardTestServer(t, &richClipboardFixture{})
	room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{Title: "Restore permission"})
	if err != nil {
		t.Fatal(err)
	}
	joined := joinCredentialFixture(t, s, room, "Controller")
	if _, err := s.manager.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{ParticipantID: joined.Participant.ID, GrantInput: true}); err != nil {
		t.Fatal(err)
	}
	s.inputGuard.Grant(joined.Participant.ID)
	body, _ := json.Marshal(protocol.RevokeParticipantRequest{ParticipantID: joined.Participant.ID})
	r := httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.ID+"/revoke", bytes.NewReader(body))
	r.SetPathValue("id", room.ID)
	r.RemoteAddr = "127.0.0.1:40000"
	w := httptest.NewRecorder()
	s.handleRevokeParticipant(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("revoke: %d %s", w.Code, w.Body.String())
	}
	if bytes.Contains(w.Body.Bytes(), []byte(joined.SessionToken)) {
		t.Fatal("revoke returned participant secret")
	}
	if _, err := s.manager.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{ParticipantID: joined.Participant.ID, GrantInput: true}); err != nil {
		t.Fatal(err)
	}
	s.inputGuard.Grant(joined.Participant.ID)
	r = participantRequest(room, joined.Participant.ID, "")
	w = httptest.NewRecorder()
	s.handleGuestRoomClipboardGet(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatal("reapproval dropped session binding")
	}
	r = participantRequest(room, joined.Participant.ID, joined.SessionToken)
	w = httptest.NewRecorder()
	s.handleGuestRoomClipboardGet(w, r)
	if w.Code != http.StatusOK {
		t.Fatal("original participant credential no longer works after deliberate reapproval")
	}
}

func TestParticipantCredentialLifecycleAndCapacity(t *testing.T) {
	s := clipboardTestServer(t, nil)
	room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{Title: "Lifecycle"})
	if err != nil {
		t.Fatal(err)
	}
	joined := joinCredentialFixture(t, s, room, "Leaving")
	if _, err := s.manager.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{ParticipantID: joined.Participant.ID}); err != nil {
		t.Fatal(err)
	}
	r := participantRequest(room, joined.Participant.ID, joined.SessionToken)
	w := httptest.NewRecorder()
	s.handleLeaveRoom(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("leave: %d %s", w.Code, w.Body.String())
	}
	if _, exists := s.participantSessions[participantSessionKey(room.ID, joined.Participant.ID)]; exists {
		t.Fatal("left participant session retained")
	}
	second := joinCredentialFixture(t, s, room, "Closing")
	r = httptest.NewRequest(http.MethodDelete, "/api/rooms/"+room.ID, nil)
	r.SetPathValue("id", room.ID)
	r.RemoteAddr = "127.0.0.1:40000"
	w = httptest.NewRecorder()
	s.handleCloseRoom(w, r)
	if w.Code != http.StatusOK {
		t.Fatal("room close failed")
	}
	if _, exists := s.participantSessions[participantSessionKey(room.ID, second.Participant.ID)]; exists {
		t.Fatal("closed room session retained")
	}
	// Expired records are pruned before bounded storage rejects a new join.
	room, err = s.manager.CreateRoom(protocol.CreateRoomRequest{Title: "Capacity"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxParticipantSessions; i++ {
		s.participantSessions[string(rune(i+1))] = participantSession{expiresAt: time.Now().Add(-time.Second)}
	}
	_ = joinCredentialFixture(t, s, room, "After expiry")
	if len(s.participantSessions) != 1 {
		t.Fatalf("expired credential records retained: %d", len(s.participantSessions))
	}
}
