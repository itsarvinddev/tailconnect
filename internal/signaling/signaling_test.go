package signaling

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/itsarvinddev/tailassist/internal/protocol"
	"github.com/itsarvinddev/tailassist/internal/tailnet"
)

func TestRoomLifecycleAndApprovalGate(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	mgr := NewManager(ManagerConfig{
		HostName:   "arvind-linux",
		DefaultTTL: 30 * time.Minute,
		Now:        func() time.Time { return now },
	})

	room, err := mgr.CreateRoom(protocol.CreateRoomRequest{
		Title: "Pair Debugging",
		Mode:  protocol.RoomModeGuestFunnel,
	})
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	if len(room.PIN) != 6 {
		t.Fatalf("expected 6-digit PIN, got %q", room.PIN)
	}
	if room.Token == "" {
		t.Fatal("expected non-empty room token")
	}

	// Wrong token rejected.
	_, err = mgr.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token:       "wrong-token",
		PIN:         room.PIN,
		DisplayName: "Guest A",
	}, "")
	if !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken, got %v", err)
	}

	// Wrong PIN rejected.
	wrongPIN := "000000"
	if room.PIN == wrongPIN {
		wrongPIN = "999999"
	}
	_, err = mgr.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         wrongPIN,
		DisplayName: "Guest A",
	}, "")
	if !errors.Is(err, ErrInvalidPIN) {
		t.Fatalf("expected ErrInvalidPIN, got %v", err)
	}

	// Valid join enters pending_approval with view-only default.
	guest, err := mgr.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         room.PIN,
		DisplayName: "Guest A",
		Role:        protocol.RoleGuest,
	}, "")
	if err != nil {
		t.Fatalf("RequestJoin failed: %v", err)
	}
	if guest.ApprovalState != protocol.ApprovalPending {
		t.Fatalf("expected pending_approval, got %q", guest.ApprovalState)
	}
	if guest.InputGranted {
		t.Fatal("expected InputGranted=false by default")
	}

	// Approve participant.
	approved, err := mgr.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{
		ParticipantID: guest.ID,
		GrantInput:    true,
	})
	if err != nil {
		t.Fatalf("ApproveParticipant failed: %v", err)
	}
	if approved.ApprovalState != protocol.ApprovalApproved || !approved.InputGranted {
		t.Fatalf("unexpected approved participant: %+v", approved)
	}

	// Revoke participant immediately clears input grant.
	revoked, err := mgr.RevokeParticipant(room.ID, protocol.RevokeParticipantRequest{
		ParticipantID: guest.ID,
		Reason:        "session complete",
	})
	if err != nil {
		t.Fatalf("RevokeParticipant failed: %v", err)
	}
	if revoked.ApprovalState != protocol.ApprovalRevoked || revoked.InputGranted {
		t.Fatalf("unexpected revoked participant: %+v", revoked)
	}

	// Advance time past TTL -> room expires.
	now = now.Add(31 * time.Minute)
	_, err = mgr.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         room.PIN,
		DisplayName: "Late Guest",
	}, "")
	if !errors.Is(err, ErrRoomExpired) {
		t.Fatalf("expected ErrRoomExpired, got %v", err)
	}
	if mgr.ActiveRoomCount() != 0 {
		t.Fatalf("expected 0 active rooms after expiry, got %d", mgr.ActiveRoomCount())
	}
}

func TestHTTPHandlersEndToEnd(t *testing.T) {
	node := tailnet.NewLocalDevNode("test-box", "127.0.0.1:7443")
	mgr := NewManager(ManagerConfig{HostName: "test-box"})
	srv := NewServer(ServerConfig{
		Version:    "0.1.0-test",
		Manager:    mgr,
		Node:       node,
		EmbeddedUI: true,
	})

	// 1. GET /api/health
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/health status = %d, want 200", rec.Code)
	}
	var health protocol.HealthResponse
	if err := json.NewDecoder(rec.Body).Decode(&health); err != nil {
		t.Fatalf("decode health failed: %v", err)
	}
	if health.Status != "ok" || !health.EmbeddedUI {
		t.Fatalf("unexpected health payload: %+v", health)
	}

	// 2. POST /api/rooms
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/rooms", bytes.NewBufferString(`{"title":"Support Desk"}`)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/rooms status = %d, want 201 (%s)", rec.Code, rec.Body.String())
	}
	var created protocol.CreateRoomResponse
	if err := json.NewDecoder(rec.Body).Decode(&created); err != nil {
		t.Fatalf("decode create room failed: %v", err)
	}

	// 3. POST /api/rooms/{id}/join
	joinBody, _ := json.Marshal(protocol.JoinRoomRequest{
		Token:       created.Room.Token,
		PIN:         created.Room.PIN,
		DisplayName: "Remote Helper",
		Role:        protocol.RoleGuest,
	})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/rooms/"+created.Room.ID+"/join", bytes.NewReader(joinBody)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST join status = %d, want 202 (%s)", rec.Code, rec.Body.String())
	}
	var joined protocol.JoinRoomResponse
	if err := json.NewDecoder(rec.Body).Decode(&joined); err != nil {
		t.Fatalf("decode join response failed: %v", err)
	}

	// 4. POST /api/rooms/{id}/approve
	approveBody, _ := json.Marshal(protocol.ApproveParticipantRequest{
		ParticipantID: joined.Participant.ID,
	})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/rooms/"+created.Room.ID+"/approve", bytes.NewReader(approveBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST approve status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}

	// 5. POST /api/rooms/{id}/revoke
	revokeBody, _ := json.Marshal(protocol.RevokeParticipantRequest{
		ParticipantID: joined.Participant.ID,
		Reason:        "done",
	})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/rooms/"+created.Room.ID+"/revoke", bytes.NewReader(revokeBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST revoke status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}

	// 6. DELETE /api/rooms/{id}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/rooms/"+created.Room.ID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE room status = %d, want 200", rec.Code)
	}
}

func TestManagerConcurrentAccess(t *testing.T) {
	mgr := NewManager(ManagerConfig{HostName: "race-host"})
	room, err := mgr.CreateRoom(protocol.CreateRoomRequest{Title: "Concurrent"})
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := mgr.RequestJoin(room.ID, protocol.JoinRoomRequest{
				Token:       room.Token,
				PIN:         room.PIN,
				DisplayName: "Peer",
			}, "")
			if err != nil {
				t.Errorf("concurrent RequestJoin failed: %v", err)
				return
			}
			_, _ = mgr.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{ParticipantID: p.ID})
			_ = mgr.ListRooms()
		}()
	}
	wg.Wait()

	snap, err := mgr.GetRoom(room.ID)
	if err != nil {
		t.Fatalf("GetRoom failed: %v", err)
	}
	if snap.ApprovedCount != 17 { // 1 host + 16 peers
		t.Fatalf("expected 17 approved participants, got %d", snap.ApprovedCount)
	}
}
