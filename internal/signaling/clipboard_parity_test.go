package signaling

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/itsarvinddev/tailconnect/internal/clipboard"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
)

type richClipboardFixture struct {
	mu       sync.Mutex
	item     clipboard.Item
	writeErr error
	writes   int
}

func (f *richClipboardFixture) Read(context.Context) (clipboard.Item, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.item, nil
}
func (f *richClipboardFixture) Write(_ context.Context, item clipboard.Item) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes++
	if f.writeErr != nil {
		return f.writeErr
	}
	f.item = item
	return nil
}
func (f *richClipboardFixture) Watch(context.Context) (<-chan clipboard.Item, error) {
	ch := make(chan clipboard.Item)
	close(ch)
	return ch, nil
}

func clipboardTestServer(t *testing.T, syncer clipboard.Syncer) *Server {
	t.Helper()
	s := NewServer(ServerConfig{Manager: NewManager(ManagerConfig{HostName: "clipboard-test"}), Node: tailnet.NewLocalDevNode("clipboard-test", "127.0.0.1:0"), ClipboardSyncer: syncer})
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestLocalClipboardBinaryRoundTripAndLegacyText(t *testing.T) {
	var pngBytes bytes.Buffer
	if err := png.Encode(&pngBytes, image.NewNRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	f := &richClipboardFixture{item: clipboard.Item{MIMEType: "image/png", Data: pngBytes.Bytes()}}
	s := clipboardTestServer(t, f)
	get := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7443/api/local/clipboard/read", nil)
	get.RemoteAddr = "127.0.0.1:32100"
	rec := httptest.NewRecorder()
	s.handleLocalClipboardRead(rec, get)
	var response struct {
		MIME   string `json:"mime_type"`
		Base64 string `json:"content_base64"`
		Text   string `json:"text"`
		Size   int    `json:"byte_size"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.MIME != "image/png" || response.Text != "" || response.Size != pngBytes.Len() || response.Base64 != base64.StdEncoding.EncodeToString(pngBytes.Bytes()) {
		t.Fatalf("binary read corrupted: %+v", response)
	}
	post := func(payload string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7443/api/local/clipboard/write", strings.NewReader(payload))
		r.RemoteAddr = "127.0.0.1:32100"
		out := httptest.NewRecorder()
		s.handleLocalClipboardWrite(out, r)
		return out
	}
	out := post(`{"mime_type":"image/png","content_base64":"` + response.Base64 + `"}`)
	if out.Code != http.StatusOK || !bytes.Contains(out.Body.Bytes(), []byte(`"written":true`)) {
		t.Fatalf("binary write failed: %d %s", out.Code, out.Body.String())
	}
	if !bytes.Equal(f.item.Data, pngBytes.Bytes()) {
		t.Fatal("binary bytes changed")
	}
	out = post(`{"text":"日本語 🐈"}`)
	if out.Code != http.StatusOK || string(f.item.Data) != "日本語 🐈" {
		t.Fatalf("legacy text failed: %s", out.Body.String())
	}
	for _, payload := range []string{`{"text":"x","content_base64":"eA=="}`, `{"mime_type":"text/uri-list","text":"file:///private"}`, `{"mime_type":"image/png","content_base64":"eA=="}`, `{"text":"x"} {"text":"y"}`} {
		if out := post(payload); out.Code != http.StatusBadRequest {
			t.Fatalf("invalid request accepted: %s -> %d %s", payload, out.Code, out.Body.String())
		}
	}
	// The generic JSON reader caps at 1 MiB; clipboard transport must support
	// complete payloads up to its independent 2 MiB limit.
	large := strings.Repeat("a", (1<<20)+100)
	out = post(`{"content_base64":"` + base64.StdEncoding.EncodeToString([]byte(large)) + `"}`)
	if out.Code != http.StatusOK || len(f.item.Data) != len(large) {
		t.Fatalf("large valid clipboard truncated: %d %s", out.Code, out.Body.String())
	}
}

func TestClipboardJSONRejectsOversizeAndTrailingValues(t *testing.T) {
	for _, raw := range []string{`{} {}`, `{"text":"hello"} trailing`, `{}` + strings.Repeat(" ", maxClipboardJSONBytes)} {
		var value map[string]any
		if err := decodeClipboardJSON(strings.NewReader(raw), &value); err == nil {
			t.Fatal("invalid clipboard JSON accepted")
		}
	}
}

func approvedClipboardPeer(t *testing.T, s *Server, room protocol.Room, name string, control bool) protocol.Participant {
	t.Helper()
	p, err := s.manager.RequestJoin(room.ID, protocol.JoinRoomRequest{Token: room.Token, PIN: room.PIN, DisplayName: name, Role: protocol.RoleGuest}, "")
	if err != nil {
		t.Fatal(err)
	}
	p, err = s.manager.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{ParticipantID: p.ID, GrantInput: control})
	if err != nil {
		t.Fatal(err)
	}
	if control {
		s.inputGuard.Grant(p.ID)
	}
	return p
}

func TestClipboardRequiresOwnControlAndScopesRoomHistory(t *testing.T) {
	s := clipboardTestServer(t, &richClipboardFixture{})
	a, err := s.manager.CreateRoom(protocol.CreateRoomRequest{Title: "A", Mode: protocol.RoomModeGuestFunnel})
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.manager.CreateRoom(protocol.CreateRoomRequest{Title: "B", Mode: protocol.RoomModeGuestFunnel})
	if err != nil {
		t.Fatal(err)
	}
	controller := approvedClipboardPeer(t, s, a, "Controller", true)
	observer := approvedClipboardPeer(t, s, a, "View only", false)
	other := approvedClipboardPeer(t, s, b, "Other room", true)
	// Inspect actual outbound targeting without opening a network connection.
	viewClient := newWSClient(a.ID, observer.ID, nil, nil)
	s.hub.register(viewClient)
	t.Cleanup(func() { s.hub.unregister(viewClient) })
	for _, peer := range []string{observer.ID, "not-a-room-member"} {
		if s.canSyncClipboard(a.ID, peer) {
			t.Fatalf("unauthorized peer %s may sync clipboard", peer)
		}
		if _, _, status, err := s.applyClipboardUpdate(context.Background(), a.ID, peer, "text/plain", []byte("untrusted"), false); status != http.StatusForbidden || err == nil {
			t.Fatal("unauthorized peer wrote clipboard")
		}
	}
	if !s.canSyncClipboard(a.ID, controller.ID) || !s.canSyncClipboard(a.ID, rtc.HostMeetPeerID) {
		t.Fatal("controller or host denied")
	}
	ev, resp, status, err := s.applyClipboardUpdate(context.Background(), a.ID, controller.ID, "text/html", []byte("<b>Room A secret</b>"), false)
	if err != nil || status != http.StatusOK || !resp.Applied || ev.RoomID != a.ID {
		t.Fatalf("authorized update failed: %d %v", status, err)
	}
	select {
	case <-viewClient.send:
		t.Fatal("view-only WebSocket received controller clipboard")
	default:
	}
	postBody, _ := json.Marshal(protocol.ClipboardSyncRequest{OriginPeerID: hostParticipantID, MIMEType: "text/plain", ContentBase64: base64.StdEncoding.EncodeToString([]byte("spoofed host"))})
	post := httptest.NewRequest(http.MethodPost, "/api/rooms/"+a.ID+"/clipboard?token="+a.Token+"&participant_id="+observer.ID, bytes.NewReader(postBody))
	post.SetPathValue("id", a.ID)
	postRec := httptest.NewRecorder()
	s.handleGuestRoomClipboardSync(postRec, post)
	if postRec.Code != http.StatusForbidden {
		t.Fatalf("view-only HTTP POST = %d %s", postRec.Code, postRec.Body.String())
	}
	get := func(room protocol.Room, peer protocol.Participant) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.ID+"/clipboard?token="+room.Token+"&participant_id="+peer.ID, nil)
		r.SetPathValue("id", room.ID)
		out := httptest.NewRecorder()
		s.handleGuestRoomClipboardGet(out, r)
		return out
	}
	if out := get(a, observer); out.Code != http.StatusForbidden {
		t.Fatalf("view-only history response %d", out.Code)
	}
	if out := get(a, controller); out.Code != http.StatusOK || !bytes.Contains(out.Body.Bytes(), []byte(ev.ContentBase64)) {
		t.Fatalf("controller cannot read own room: %d %s", out.Code, out.Body.String())
	}
	if out := get(b, other); out.Code != http.StatusOK || bytes.Contains(out.Body.Bytes(), []byte(ev.ContentBase64)) || bytes.Contains(out.Body.Bytes(), []byte(ev.SHA256)) {
		t.Fatalf("cross-room clipboard leak: %d %s", out.Code, out.Body.String())
	}
	if _, err := s.manager.SetParticipantInputGrant(a.ID, controller.ID, false); err != nil {
		t.Fatal(err)
	}
	s.inputGuard.Revoke(controller.ID)
	if s.canSyncClipboard(a.ID, controller.ID) {
		t.Fatal("revoked controller retains clipboard access")
	}
}

func TestClipboardDataChannelHonorsOwnPermissionAndIntegrity(t *testing.T) {
	s, room, controller, _ := newBinaryInputTestServer(t)
	observer := approvedClipboardPeer(t, s, room, "Observer", false)
	data := []byte("RTC clipboard")
	ev := protocol.ClipboardEvent{RoomID: "spoofed-room", EventID: "cb_test", OriginPeerID: hostParticipantID, MIMEType: "text/plain", ContentBase64: base64.StdEncoding.EncodeToString(data), ByteSize: int64(len(data)), SHA256: clipboard.ComputeSHA256(data)}
	raw, _ := json.Marshal(ev)
	if err := s.rtc.Router().Route(context.Background(), room.ID, observer.ID, rtc.ChannelClipboard, raw); err == nil {
		t.Fatal("view-only data channel may write clipboard")
	}
	if len(s.roomClipboardEvents(room.ID)) != 0 {
		t.Fatal("denied event entered clipboard history")
	}
	ev.ByteSize++
	bad, _ := json.Marshal(ev)
	if err := s.rtc.Router().Route(context.Background(), room.ID, controller.ID, rtc.ChannelClipboard, bad); err == nil {
		t.Fatal("invalid byte_size accepted")
	}
	ev.ByteSize--
	ev.SHA256 = strings.Repeat("0", 64)
	bad, _ = json.Marshal(ev)
	if err := s.rtc.Router().Route(context.Background(), room.ID, controller.ID, rtc.ChannelClipboard, bad); err == nil {
		t.Fatal("invalid SHA256 accepted")
	}
	if err := s.rtc.Router().Route(context.Background(), room.ID, controller.ID, rtc.ChannelClipboard, raw); err != nil {
		t.Fatal(err)
	}
	events := s.roomClipboardEvents(room.ID)
	if len(events) != 1 || events[0].OriginPeerID != controller.ID || events[0].RoomID != room.ID {
		t.Fatalf("RTC identity/room spoofing: %+v", events)
	}
	s.inputGuard.Revoke(controller.ID)
	if err := s.rtc.Router().Route(context.Background(), room.ID, controller.ID, rtc.ChannelClipboard, raw); err == nil {
		t.Fatal("revoked data channel retains clipboard access")
	}
}

func TestHostClipboardWatcherExcludesUnrelatedPeerControl(t *testing.T) {
	s := clipboardTestServer(t, &richClipboardFixture{})
	room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{Title: "Peer control"})
	if err != nil {
		t.Fatal(err)
	}
	sharer := approvedClipboardPeer(t, s, room, "Sharer", false)
	controller := approvedClipboardPeer(t, s, room, "Controller", false)
	s.setRoomScreenShare(context.Background(), room.ID, sharer.ID, true, true)
	if err := s.setPeerControlGrant(context.Background(), room.ID, sharer.ID, controller.ID, true); err != nil {
		t.Fatal(err)
	}
	if !s.canSyncClipboard(room.ID, sharer.ID) || !s.canSyncClipboard(room.ID, controller.ID) {
		t.Fatal("authorized peer control relationship denied")
	}
	if rooms := s.activeRemoteControlRoomIDs(); len(rooms) != 0 {
		t.Fatalf("unrelated host clipboard would be shared into peer control: %v", rooms)
	}
	if err := s.setPeerControlGrant(context.Background(), room.ID, sharer.ID, hostParticipantID, true); err != nil {
		t.Fatal(err)
	}
	if rooms := s.activeRemoteControlRoomIDs(); len(rooms) != 1 || rooms[0] != room.ID {
		t.Fatalf("host controlling peer is not eligible: %v", rooms)
	}
}

func TestClipboardWriteFailureCanRetryAndDoesNotPublishHistory(t *testing.T) {
	f := &richClipboardFixture{writeErr: errors.New("clipboard busy")}
	s := clipboardTestServer(t, f)
	room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{Title: "Retry"})
	if err != nil {
		t.Fatal(err)
	}
	p := approvedClipboardPeer(t, s, room, "Controller", true)
	_, _, status, err := s.applyClipboardUpdate(context.Background(), room.ID, p.ID, "text/plain", []byte("retry"), false)
	if err == nil || status != http.StatusBadGateway || len(s.roomClipboardEvents(room.ID)) != 0 {
		t.Fatal("failed OS write was reported as applied")
	}
	f.writeErr = nil
	_, resp, status, err := s.applyClipboardUpdate(context.Background(), room.ID, p.ID, "text/plain", []byte("retry"), false)
	if err != nil || status != http.StatusOK || !resp.Applied {
		t.Fatalf("failed write poisoned retry: %d %+v %v", status, resp, err)
	}
}
