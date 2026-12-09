package signaling

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/itsarvinddev/tailassist/internal/clipboard"
	"github.com/itsarvinddev/tailassist/internal/files"
	"github.com/itsarvinddev/tailassist/internal/protocol"
	"github.com/itsarvinddev/tailassist/internal/tailnet"
)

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

	// Viewer offers a file via GuestHandler -> Host approves -> Viewer uploads -> downloads back.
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

	// Host approves on Host mux.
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
}
