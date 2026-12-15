package signaling

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/clipboard"
	"github.com/itsarvinddev/tailconnect/internal/files"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
)

type spyClipboardSyncer struct {
	mu      sync.Mutex
	written []clipboard.Item
	done    chan clipboard.Item
}

func newSpyClipboardSyncer() *spyClipboardSyncer {
	return &spyClipboardSyncer{done: make(chan clipboard.Item, 8)}
}

func (s *spyClipboardSyncer) Read(_ context.Context) (clipboard.Item, error) {
	return clipboard.Item{}, nil
}

func (s *spyClipboardSyncer) Write(_ context.Context, item clipboard.Item) error {
	s.mu.Lock()
	s.written = append(s.written, item)
	s.mu.Unlock()
	select {
	case s.done <- item:
	default:
	}
	return nil
}

func (s *spyClipboardSyncer) Watch(_ context.Context) (<-chan clipboard.Item, error) {
	ch := make(chan clipboard.Item)
	close(ch)
	return ch, nil
}

func TestPhase3ResumableFileTransferEndpoints(t *testing.T) {
	fileMgr, err := files.NewManager(t.TempDir(), 1024*1024)
	if err != nil {
		t.Fatalf("files.NewManager failed: %v", err)
	}
	srv := NewServer(ServerConfig{
		Version: "0.3.0-test",
		Manager: NewManager(ManagerConfig{HostName: "files-host"}),
		Node:    tailnet.NewLocalDevNode("files-host", "127.0.0.1:7443"),
		Files:   fileMgr,
	})

	payload := []byte("TailAssist-Phase3-Resumable-HTTPS-Transfer-Payload-OK!")
	sum := sha256.Sum256(payload)
	expectedHash := hex.EncodeToString(sum[:])

	// 1. Offer a file with a path-traversal name -> sanitized.
	offerBody, _ := json.Marshal(protocol.CreateTransferRequest{
		SenderPeerID:   "p_guest1",
		FileName:       `..\..\secret\report.txt`,
		SizeBytes:      int64(len(payload)),
		MIMEType:       "text/plain",
		ExpectedSHA256: expectedHash,
	})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/transfers", bytes.NewReader(offerBody)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/transfers = %d, want 201 (%s)", rec.Code, rec.Body.String())
	}
	var tr protocol.TransferRecord
	if err := json.NewDecoder(rec.Body).Decode(&tr); err != nil {
		t.Fatalf("decode offer response: %v", err)
	}
	if tr.SafeFileName != "report.txt" || tr.Status != "offered" {
		t.Fatalf("unexpected offer: %+v", tr)
	}

	// 2. Upload before approval -> 403 Forbidden.
	req := httptest.NewRequest(http.MethodPost, "/api/transfers/"+tr.ID+"/chunks", bytes.NewReader(payload[:10]))
	req.Header.Set("X-Chunk-Offset", "0")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("upload before approval = %d, want 403 (%s)", rec.Code, rec.Body.String())
	}

	// 3. Approve transfer.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/transfers/"+tr.ID+"/approve", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("approve transfer = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}

	// 4. Upload chunk 1 via X-Chunk-Offset.
	req = httptest.NewRequest(http.MethodPost, "/api/transfers/"+tr.ID+"/chunks", bytes.NewReader(payload[:20]))
	req.Header.Set("X-Chunk-Offset", "0")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("chunk 1 upload = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}

	// 5. Wrong resume offset -> 409 Conflict.
	req = httptest.NewRequest(http.MethodPost, "/api/transfers/"+tr.ID+"/chunks", bytes.NewReader(payload[5:15]))
	req.Header.Set("X-Chunk-Offset", "5")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("offset mismatch upload = %d, want 409 (%s)", rec.Code, rec.Body.String())
	}

	// 6. Upload chunk 2 via Content-Range -> auto-finalizes & SHA-256 verifies!
	req = httptest.NewRequest(http.MethodPost, "/api/transfers/"+tr.ID+"/chunks", bytes.NewReader(payload[20:]))
	req.Header.Set("Content-Range", "bytes 20-53/54")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("chunk 2 upload = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	var done protocol.TransferRecord
	if err := json.NewDecoder(rec.Body).Decode(&done); err != nil {
		t.Fatalf("decode finalized transfer: %v", err)
	}
	if done.Status != "completed" || done.ComputedSHA256 != expectedHash || done.BytesTransferred != int64(len(payload)) {
		t.Fatalf("unexpected finalized transfer: %+v", done)
	}

	// 7. Partial HTTP Range download (206 Partial Content) + sandbox CSP header.
	req = httptest.NewRequest(http.MethodGet, "/api/transfers/"+tr.ID+"/chunks", nil)
	req.Header.Set("Range", "bytes=0-9")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("Range download = %d, want 206 (%s)", rec.Code, rec.Body.String())
	}
	if !bytes.Equal(rec.Body.Bytes(), payload[:10]) {
		t.Fatalf("Range body = %q, want %q", rec.Body.String(), string(payload[:10]))
	}
	if rec.Header().Get("Content-Security-Policy") != "sandbox" {
		t.Fatalf("missing sandbox CSP header: %q", rec.Header().Get("Content-Security-Policy"))
	}
	if rec.Header().Get("X-TailAssist-SHA256") != expectedHash {
		t.Fatalf("missing SHA-256 header: %q", rec.Header().Get("X-TailAssist-SHA256"))
	}

	// 8. Full download returns exact payload.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/transfers/"+tr.ID+"/chunks", nil))
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), payload) {
		t.Fatalf("full download failed: code=%d body=%q", rec.Code, rec.Body.String())
	}

	// 9. SHA-256 mismatch returns 422 Unprocessable Entity.
	badOffer, _ := json.Marshal(protocol.CreateTransferRequest{
		SenderPeerID:   "p_guest1",
		FileName:       "corrupt.bin",
		SizeBytes:      4,
		ExpectedSHA256: hex.EncodeToString(make([]byte, 32)),
	})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/transfers", bytes.NewReader(badOffer)))
	var badTr protocol.TransferRecord
	_ = json.NewDecoder(rec.Body).Decode(&badTr)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/transfers/"+badTr.ID+"/approve", nil))

	req = httptest.NewRequest(http.MethodPost, "/api/transfers/"+badTr.ID+"/chunks", bytes.NewReader([]byte("test")))
	req.Header.Set("X-Chunk-Offset", "0")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("SHA-256 mismatch = %d, want 422 (%s)", rec.Code, rec.Body.String())
	}

	// 10. Rejecting an offer marks it rejected and blocks subsequent uploads.
	rejOffer, _ := json.Marshal(protocol.CreateTransferRequest{
		SenderPeerID: "p_guest1",
		FileName:     "blocked.exe",
		SizeBytes:    5,
	})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/transfers", bytes.NewReader(rejOffer)))
	var rejTr protocol.TransferRecord
	_ = json.NewDecoder(rec.Body).Decode(&rejTr)

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/transfers/"+rejTr.ID+"/reject", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("reject transfer = %d, want 200", rec.Code)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/transfers/"+rejTr.ID+"/chunks", bytes.NewReader([]byte("12345")))
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("upload after reject = %d, want 403", rec.Code)
	}
}

func TestPhase3ClipboardSyncChatAndMeetEndpoints(t *testing.T) {
	mgr := NewManager(ManagerConfig{HostName: "collab-host"})
	srv := NewServer(ServerConfig{
		Version: "0.3.0-test",
		Manager: mgr,
		Node:    tailnet.NewLocalDevNode("collab-host", "127.0.0.1:7443"),
		ClipboardGuard: clipboard.NewLoopGuard(clipboard.LoopGuardConfig{
			MaxBytes: 32,
			TTL:      10 * time.Second,
		}),
		EnableRTC: true,
	})
	defer func() { _ = srv.Close() }()

	room, err := mgr.CreateRoom(protocol.CreateRoomRequest{Title: "Group Standup", Mode: protocol.RoomModePrivateTailnet})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	// 1. Valid clipboard sync succeeds.
	helloB64 := base64.StdEncoding.EncodeToString([]byte("hello clipboard"))
	body, _ := json.Marshal(protocol.ClipboardSyncRequest{
		RoomID:        room.ID,
		OriginPeerID:  "p_host",
		MIMEType:      "text/plain",
		ContentBase64: helloB64,
	})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/clipboard/sync", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("first clipboard sync = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	var cbResp protocol.ClipboardSyncResponse
	_ = json.NewDecoder(rec.Body).Decode(&cbResp)
	if !cbResp.Applied || len(cbResp.SHA256) != 64 {
		t.Fatalf("unexpected first clipboard response: %+v", cbResp)
	}

	// 2. Identical echo is suppressed by SHA-256 LoopGuard.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/clipboard/sync", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("loop clipboard sync = %d, want 200", rec.Code)
	}
	var loopResp protocol.ClipboardSyncResponse
	_ = json.NewDecoder(rec.Body).Decode(&loopResp)
	if loopResp.Applied || loopResp.Reason != "loop_suppressed" {
		t.Fatalf("expected loop_suppressed, got %+v", loopResp)
	}

	// 3. Sensitive password manager payload is blocked (422).
	sensBody, _ := json.Marshal(protocol.ClipboardSyncRequest{
		RoomID:        room.ID,
		MIMEType:      "text/plain",
		ContentBase64: base64.StdEncoding.EncodeToString([]byte("hunter2")),
		Sensitive:     true,
	})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/clipboard/sync", bytes.NewReader(sensBody)))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("sensitive clipboard sync = %d, want 422 (%s)", rec.Code, rec.Body.String())
	}

	// 4. Oversize payload (>32 bytes) returns 413 Payload Too Large.
	bigBody, _ := json.Marshal(protocol.ClipboardSyncRequest{
		RoomID:        room.ID,
		MIMEType:      "text/plain",
		ContentBase64: base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("A"), 64)),
	})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/clipboard/sync", bytes.NewReader(bigBody)))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize clipboard sync = %d, want 413 (%s)", rec.Code, rec.Body.String())
	}

	// 5. GET /api/clipboard reports counters & history.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/clipboard", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/clipboard = %d, want 200", rec.Code)
	}
	var cbStatus protocol.ClipboardStatusResponse
	_ = json.NewDecoder(rec.Body).Decode(&cbStatus)
	if cbStatus.SuppressedLoops != 1 || cbStatus.BlockedSensitive != 1 || len(cbStatus.RecentEvents) != 1 {
		t.Fatalf("unexpected clipboard status: %+v", cbStatus)
	}

	// 6. Room chat POST & GET round-trip.
	chatBody, _ := json.Marshal(protocol.SendChatRequest{
		SenderID:   "p_host",
		SenderName: "Host User",
		Body:       "Hello team, starting screen share!",
	})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.ID+"/chat", bytes.NewReader(chatBody)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST chat = %d, want 201 (%s)", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.ID+"/chat", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET chat = %d, want 200", rec.Code)
	}
	var chatResp protocol.RoomChatResponse
	_ = json.NewDecoder(rec.Body).Decode(&chatResp)
	if len(chatResp.Messages) != 1 || chatResp.Messages[0].Body != "Hello team, starting screen share!" {
		t.Fatalf("unexpected chat history: %+v", chatResp)
	}

	// 7. Meet Mini-SFU status endpoint.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.ID+"/meet", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET meet status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	var meetResp protocol.MeetStatusResponse
	_ = json.NewDecoder(rec.Body).Decode(&meetResp)
	if meetResp.RoomID != room.ID || meetResp.MaxPeers != 6 {
		t.Fatalf("unexpected meet status: %+v", meetResp)
	}
}

func TestPhase3ViewerRoomTransfersOverGuestHandler(t *testing.T) {
	fileMgr, err := files.NewManager(t.TempDir(), 1024*1024)
	if err != nil {
		t.Fatalf("files.NewManager: %v", err)
	}
	mgr := NewManager(ManagerConfig{HostName: "share-host"})
	srv := NewServer(ServerConfig{
		Version: "0.4.0-test",
		Manager: mgr,
		Node:    tailnet.NewLocalDevNode("share-host", "127.0.0.1:0"),
		Files:   fileMgr,
	})
	guest := srv.GuestHandler()

	room, err := mgr.CreateRoom(protocol.CreateRoomRequest{Title: "File Share", Mode: protocol.RoomModeGuestFunnel})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	viewer, err := mgr.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         room.PIN,
		DisplayName: "Viewer",
		Role:        protocol.RoleGuest,
	}, "")
	if err != nil {
		t.Fatalf("RequestJoin: %v", err)
	}

	// Wrong token -> 401; unapproved viewer -> 403.
	rec := httptest.NewRecorder()
	guest.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.ID+"/transfers?token=bad&participant_id="+viewer.ID, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token status = %d, want 401", rec.Code)
	}
	rec = httptest.NewRecorder()
	guest.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.ID+"/transfers?token="+room.Token+"&participant_id="+viewer.ID, nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("unapproved viewer status = %d, want 403", rec.Code)
	}

	// Approve viewer.
	if _, err := mgr.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{ParticipantID: viewer.ID}); err != nil {
		t.Fatalf("ApproveParticipant: %v", err)
	}
	qs := "?token=" + room.Token + "&participant_id=" + viewer.ID

	// Approved viewer creates a file transfer via GuestHandler -> auto-approved immediately -> uploads -> downloads back.
	data := []byte("viewer-to-host-verified-file")
	sum := sha256.Sum256(data)
	offerBody, _ := json.Marshal(protocol.CreateTransferRequest{
		FileName:       "notes.txt",
		SizeBytes:      int64(len(data)),
		ExpectedSHA256: hex.EncodeToString(sum[:]),
	})
	rec = httptest.NewRecorder()
	guest.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.ID+"/transfers"+qs, bytes.NewReader(offerBody)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("viewer offer status = %d, want 201 (%s)", rec.Code, rec.Body.String())
	}
	var tr protocol.TransferRecord
	_ = json.NewDecoder(rec.Body).Decode(&tr)
	if tr.SenderPeerID != viewer.ID {
		t.Fatalf("expected sender_peer_id=%s, got %q", viewer.ID, tr.SenderPeerID)
	}
	if tr.Status != "approved" {
		t.Fatalf("expected approved room transfer to auto-approve immediately, got %q", tr.Status)
	}

	// Host approve endpoint remains idempotent on already-approved room transfers.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/transfers/"+tr.ID+"/approve", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("host approve status = %d, want 200", rec.Code)
	}

	// Viewer uploads chunks via GuestHandler.
	upReq := httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.ID+"/transfers/"+tr.ID+"/chunks"+qs, bytes.NewReader(data))
	upReq.Header.Set("X-Chunk-Offset", "0")
	rec = httptest.NewRecorder()
	guest.ServeHTTP(rec, upReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("viewer chunk upload status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}

	// Viewer downloads file via GuestHandler.
	rec = httptest.NewRecorder()
	guest.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.ID+"/transfers/"+tr.ID+"/chunks"+qs, nil))
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), data) {
		t.Fatalf("viewer download failed: code=%d body=%q", rec.Code, rec.Body.String())
	}

	// Cross-room transfer isolation: a transfer created in Room B is invisible and inaccessible to Room A.
	roomB, err := mgr.CreateRoom(protocol.CreateRoomRequest{Title: "Other Room", Mode: protocol.RoomModePrivateTailnet})
	if err != nil {
		t.Fatalf("CreateRoom B: %v", err)
	}
	hostOfferB, _ := json.Marshal(protocol.CreateTransferRequest{
		RoomID:    roomB.ID,
		FileName:  "secret-b.txt",
		SizeBytes: 5,
	})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/transfers", bytes.NewReader(hostOfferB)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("host offer B = %d, want 201", rec.Code)
	}
	var trB protocol.TransferRecord
	_ = json.NewDecoder(rec.Body).Decode(&trB)

	rec = httptest.NewRecorder()
	guest.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.ID+"/transfers"+qs, nil))
	var listA protocol.ListTransfersResponse
	_ = json.NewDecoder(rec.Body).Decode(&listA)
	for _, item := range listA.Transfers {
		if item.ID == trB.ID {
			t.Fatalf("room A leaked room B transfer %s", trB.ID)
		}
	}
	rec = httptest.NewRecorder()
	guest.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.ID+"/transfers/"+trB.ID+"/chunks"+qs, nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("cross-room download status = %d, want 404", rec.Code)
	}

	// Viewer can cancel their own offered transfer.
	cancelOffer, _ := json.Marshal(protocol.CreateTransferRequest{
		FileName:  "abort-me.bin",
		SizeBytes: 12,
	})
	rec = httptest.NewRecorder()
	guest.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.ID+"/transfers"+qs, bytes.NewReader(cancelOffer)))
	var cancelTr protocol.TransferRecord
	_ = json.NewDecoder(rec.Body).Decode(&cancelTr)

	rec = httptest.NewRecorder()
	guest.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.ID+"/transfers/"+cancelTr.ID+"/cancel"+qs, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("viewer cancel status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	var cancelled protocol.TransferRecord
	_ = json.NewDecoder(rec.Body).Decode(&cancelled)
	if cancelled.Status != "cancelled" {
		t.Fatalf("expected status=cancelled, got %q", cancelled.Status)
	}
}

func TestPhase3ViewerRoomChatAndClipboardWithOSSync(t *testing.T) {
	spyCB := newSpyClipboardSyncer()
	mgr := NewManager(ManagerConfig{HostName: "collab-host"})
	srv := NewServer(ServerConfig{
		Version:         "0.4.0-test",
		Manager:         mgr,
		Node:            tailnet.NewLocalDevNode("collab-host", "127.0.0.1:0"),
		ClipboardSyncer: spyCB,
	})
	guest := srv.GuestHandler()

	room, err := mgr.CreateRoom(protocol.CreateRoomRequest{Title: "Support Room", Mode: protocol.RoomModeGuestFunnel})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	viewer, err := mgr.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         room.PIN,
		DisplayName: "Alice Guest",
		Role:        protocol.RoleGuest,
	}, "")
	if err != nil {
		t.Fatalf("RequestJoin: %v", err)
	}
	qs := "?token=" + room.Token + "&participant_id=" + viewer.ID

	// Unapproved viewer is blocked (403) on chat & clipboard.
	rec := httptest.NewRecorder()
	guest.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.ID+"/chat"+qs, nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("unapproved chat GET = %d, want 403", rec.Code)
	}

	if _, err := mgr.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{ParticipantID: viewer.ID}); err != nil {
		t.Fatalf("ApproveParticipant: %v", err)
	}

	// Approved viewer posts chat; even if they try to spoof sender_id/sender_name, server stamps real identity.
	spoofChat, _ := json.Marshal(protocol.SendChatRequest{
		SenderID:   "p_host",
		SenderName: "Fake Host",
		Body:       "Hello from guest over HTTP!",
	})
	rec = httptest.NewRecorder()
	guest.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.ID+"/chat"+qs, bytes.NewReader(spoofChat)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("guest chat POST = %d, want 201 (%s)", rec.Code, rec.Body.String())
	}
	var msg protocol.ChatMessage
	_ = json.NewDecoder(rec.Body).Decode(&msg)
	if msg.SenderID != viewer.ID || msg.SenderName != "Alice Guest" {
		t.Fatalf("expected authoritative viewer identity, got %+v", msg)
	}

	// Viewer fetches history back.
	rec = httptest.NewRecorder()
	guest.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.ID+"/chat"+qs, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("guest chat GET = %d, want 200", rec.Code)
	}
	var hist protocol.RoomChatResponse
	_ = json.NewDecoder(rec.Body).Decode(&hist)
	if len(hist.Messages) != 1 || hist.Messages[0].MessageID != msg.MessageID {
		t.Fatalf("unexpected guest chat history: %+v", hist)
	}

	// Clipboard access additionally requires this viewer's own control grant.
	if _, err := mgr.SetParticipantInputGrant(room.ID, viewer.ID, true); err != nil {
		t.Fatal(err)
	}
	srv.inputGuard.Grant(viewer.ID)
	// Controlling viewer syncs clipboard -> applied to room AND written to Host OS ClipboardSyncer.
	cbBody, _ := json.Marshal(protocol.ClipboardSyncRequest{
		MIMEType:      "text/plain",
		ContentBase64: base64.StdEncoding.EncodeToString([]byte("paste-to-host-ok")),
	})
	rec = httptest.NewRecorder()
	guest.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.ID+"/clipboard"+qs, bytes.NewReader(cbBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("guest clipboard POST = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}

	select {
	case item := <-spyCB.done:
		if string(item.Data) != "paste-to-host-ok" {
			t.Fatalf("host OS clipboard got %q, want paste-to-host-ok", string(item.Data))
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for Host OS ClipboardSyncer.Write")
	}

	rec = httptest.NewRecorder()
	guest.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.ID+"/clipboard"+qs, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("guest clipboard GET = %d, want 200", rec.Code)
	}
	var cbStatus protocol.ClipboardStatusResponse
	_ = json.NewDecoder(rec.Body).Decode(&cbStatus)
	if len(cbStatus.RecentEvents) != 1 || cbStatus.RecentEvents[0].OriginPeerID != viewer.ID {
		t.Fatalf("unexpected guest clipboard status: %+v", cbStatus)
	}
}

func TestRoomChatTransferAutoApprovesWithoutManualAccept(t *testing.T) {
	fileMgr, err := files.NewManager(t.TempDir(), 1024*1024)
	if err != nil {
		t.Fatalf("files.NewManager failed: %v", err)
	}
	mgr := NewManager(ManagerConfig{HostName: "chat-files-host"})
	srv := NewServer(ServerConfig{
		Version: "0.3.0-test",
		Manager: mgr,
		Node:    tailnet.NewLocalDevNode("chat-files-host", "127.0.0.1:7443"),
		Files:   fileMgr,
	})
	defer func() { _ = srv.Close() }()

	room, err := mgr.CreateRoom(protocol.CreateRoomRequest{
		Mode: protocol.RoomModePrivateTailnet,
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	payload := []byte("instant-chat-file-transfer")
	sum := sha256.Sum256(payload)
	offerBody, _ := json.Marshal(protocol.CreateTransferRequest{
		RoomID:         room.ID,
		SenderPeerID:   "p_host",
		FileName:       "notes.txt",
		SizeBytes:      int64(len(payload)),
		MIMEType:       "text/plain",
		ExpectedSHA256: hex.EncodeToString(sum[:]),
	})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/transfers", bytes.NewReader(offerBody)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/transfers (room-scoped) = %d, want 201 (%s)", rec.Code, rec.Body.String())
	}
	var tr protocol.TransferRecord
	if err := json.NewDecoder(rec.Body).Decode(&tr); err != nil {
		t.Fatalf("decode room transfer response: %v", err)
	}
	if tr.Status != "approved" {
		t.Fatalf("room-scoped transfer status = %q, want approved without manual accept", tr.Status)
	}

	// Chunk upload succeeds immediately without calling /approve.
	req := httptest.NewRequest(http.MethodPost, "/api/transfers/"+tr.ID+"/chunks", bytes.NewReader(payload))
	req.Header.Set("X-Chunk-Offset", "0")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("immediate chunk upload = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
}
