package signaling

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/itsarvinddev/tailconnect/internal/clipboard"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

func captureClipboardClient(t *testing.T, s *Server, roomID, peerID string) *wsClient {
	t.Helper()
	client := newWSClient(roomID, peerID, nil, nil)
	s.hub.register(client)
	t.Cleanup(func() { s.hub.unregister(client) })
	return client
}

func queuedClipboardEvents(client *wsClient) []protocol.ClipboardEvent {
	var events []protocol.ClipboardEvent
	for {
		select {
		case message := <-client.send:
			if message.env != nil && message.env.Type == protocol.SignalClipboardEvent {
				var event protocol.ClipboardEvent
				_ = json.Unmarshal(message.env.Payload, &event)
				events = append(events, event)
			}
		default:
			return events
		}
	}
}

func TestClipboardAudienceSeparatesLiveAndSuccessiveControlPairs(t *testing.T) {
	s := clipboardTestServer(t, &richClipboardFixture{})
	room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{Title: "Separate control pairs"})
	if err != nil {
		t.Fatal(err)
	}
	a := approvedClipboardPeer(t, s, room, "A", false)
	b := approvedClipboardPeer(t, s, room, "B", false)
	c := approvedClipboardPeer(t, s, room, "C", false)
	d := approvedClipboardPeer(t, s, room, "D", false)
	legacy := approvedClipboardPeer(t, s, room, "Host controller", true)
	s.setRoomScreenShare(context.Background(), room.ID, a.ID, true, true)
	if err := s.setPeerControlGrant(context.Background(), room.ID, a.ID, b.ID, true); err != nil {
		t.Fatal(err)
	}
	clients := map[string]*wsClient{}
	for _, id := range []string{hostParticipantID, a.ID, b.ID, c.ID, d.ID, legacy.ID} {
		clients[id] = captureClipboardClient(t, s, room.ID, id)
	}
	first, resp, _, err := s.applyClipboardUpdate(context.Background(), room.ID, a.ID, "text/plain", []byte("A/B private clipboard"), false)
	if err != nil || !resp.Applied {
		t.Fatalf("first control pair copy: %+v %v", resp, err)
	}
	for id, client := range clients {
		events := queuedClipboardEvents(client)
		want := id == a.ID || id == b.ID
		if (len(events) == 1) != want {
			t.Fatalf("peer %s received %d A/B copies, want delivery=%v", id, len(events), want)
		}
	}
	if !s.canSyncClipboard(room.ID, legacy.ID) {
		t.Fatal("fixture must include an unrelated authorized host controller")
	}
	if audience := s.clipboardAudience(room.ID, legacy.ID); len(audience) != 2 {
		t.Fatalf("legacy host control source shares clipboard outside its own host pair: %v", audience)
	}
	if audience := s.clipboardAudience(room.ID, hostParticipantID); len(audience) != 2 {
		t.Fatalf("host OS copy reaches unrelated peer control pair: %v", audience)
	}
	if len(s.roomClipboardEvents(room.ID, b.ID)) != 1 || len(s.roomClipboardEvents(room.ID, legacy.ID)) != 0 || len(s.roomClipboardEvents(room.ID)) != 0 {
		t.Fatal("history crosses independent control pairs")
	}
	encoded, _ := json.Marshal(first)
	if bytes.Contains(encoded, []byte("AuthorizedRecipients")) || bytes.Contains(encoded, []byte("authorized_recipients")) {
		t.Fatal("private audience leaked onto clipboard wire")
	}
	// A later C/D control session must not inherit A/B history from this room.
	s.setRoomScreenShare(context.Background(), room.ID, c.ID, true, true)
	if err := s.setPeerControlGrant(context.Background(), room.ID, c.ID, d.ID, true); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{c.ID, d.ID, legacy.ID, hostParticipantID} {
		if events := s.roomClipboardEvents(room.ID, id); len(events) != 0 {
			t.Fatalf("new audience %s inherited old history: %+v", id, events)
		}
	}
	for _, client := range clients {
		_ = queuedClipboardEvents(client)
	}
	_, resp, _, err = s.applyClipboardUpdate(context.Background(), room.ID, c.ID, "text/html", []byte("<b>C/D private clipboard</b>"), false)
	if err != nil || !resp.Applied {
		t.Fatalf("second control pair copy: %+v %v", resp, err)
	}
	for id, client := range clients {
		events := queuedClipboardEvents(client)
		want := id == c.ID || id == d.ID
		if (len(events) == 1) != want {
			t.Fatalf("peer %s received %d C/D copies, want delivery=%v", id, len(events), want)
		}
	}
	// Granting B control of C later does not expose C's earlier copy either.
	if err := s.setPeerControlGrant(context.Background(), room.ID, c.ID, b.ID, true); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.ID+"/clipboard?token="+room.Token+"&participant_id="+b.ID, nil)
	r.SetPathValue("id", room.ID)
	w := httptest.NewRecorder()
	s.handleGuestRoomClipboardGet(w, r)
	var status protocol.ClipboardStatusResponse
	if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusOK || len(status.RecentEvents) != 0 || status.LastSHA256 != "" {
		t.Fatalf("future controller inherited previous copies: %d %+v", w.Code, status)
	}
	global := httptest.NewRecorder()
	s.writeClipboardStatus(global)
	if strings.Contains(global.Body.String(), first.ContentBase64) || strings.Contains(global.Body.String(), clipboard.ComputeSHA256([]byte("<b>C/D private clipboard</b>"))) {
		t.Fatal("host global status exposes unrelated peer clipboard")
	}
}

func TestHostClipboardAudienceDoesNotExpandAfterLaterGrant(t *testing.T) {
	s := clipboardTestServer(t, &richClipboardFixture{})
	room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{Title: "Host history"})
	if err != nil {
		t.Fatal(err)
	}
	old := approvedClipboardPeer(t, s, room, "Original controller", true)
	newPeer := approvedClipboardPeer(t, s, room, "Future controller", false)
	_, resp, _, err := s.applyClipboardUpdate(context.Background(), room.ID, hostParticipantID, "text/plain", []byte("host clipboard before grant"), false)
	if err != nil || !resp.Applied {
		t.Fatal(err)
	}
	if len(s.roomClipboardEvents(room.ID, old.ID)) != 1 {
		t.Fatal("original authorized controller cannot read copy")
	}
	if _, err := s.manager.SetParticipantInputGrant(room.ID, newPeer.ID, true); err != nil {
		t.Fatal(err)
	}
	s.inputGuard.Grant(newPeer.ID)
	if len(s.roomClipboardEvents(room.ID, newPeer.ID)) != 0 {
		t.Fatal("newly granted controller can replay old host clipboard")
	}
	if _, err := s.manager.SetParticipantInputGrant(room.ID, old.ID, false); err != nil {
		t.Fatal(err)
	}
	s.inputGuard.Revoke(old.ID)
	if len(s.roomClipboardEvents(room.ID, old.ID)) != 0 {
		t.Fatal("revoked controller can replay clipboard")
	}
}
