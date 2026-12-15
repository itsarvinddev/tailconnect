package signaling

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
	"github.com/itsarvinddev/tailconnect/internal/telemetry"
)

func TestRoomLifecycleAndApprovalGate(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	mgr := NewManager(ManagerConfig{
		HostName:   "workstation-linux",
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

type captureReporter struct {
	ch chan telemetry.Event
}

func (r *captureReporter) Name() string     { return "capture" }
func (r *captureReporter) Endpoint() string { return "https://stats.example.test/v1/event" }
func (r *captureReporter) Close() error     { return nil }
func (r *captureReporter) Report(_ context.Context, ev telemetry.Event) error {
	r.ch <- ev
	return nil
}

func TestTelemetrySettingsEndpointsAndSessionEndHook(t *testing.T) {
	rep := &captureReporter{ch: make(chan telemetry.Event, 4)}
	tc, err := telemetry.NewClient(telemetry.ClientConfig{
		StatePath:      filepath.Join(t.TempDir(), "telemetry.json"),
		DefaultEnabled: false,
		AppVersion:     "0.1.0-test",
		Reporter:       rep,
		Getenv:         func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("telemetry.NewClient failed: %v", err)
	}
	defer func() { _ = tc.Close() }()

	srv := NewServer(ServerConfig{
		Version:   "0.1.0-test",
		Manager:   NewManager(ManagerConfig{HostName: "telemetry-host"}),
		Node:      tailnet.NewLocalDevNode("telemetry-host", "127.0.0.1:7443"),
		Telemetry: tc,
	})

	// GET starts disabled by default.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/settings/telemetry", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET telemetry status = %d, want 200", rec.Code)
	}
	var st protocol.TelemetryStatus
	if err := json.NewDecoder(rec.Body).Decode(&st); err != nil {
		t.Fatalf("decode telemetry status: %v", err)
	}
	if st.Enabled {
		t.Fatal("expected initial telemetry enabled=false")
	}

	// PATCH enables telemetry.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPatch, "/api/settings/telemetry", bytes.NewBufferString(`{"enabled":true}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH telemetry status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	if !tc.Enabled() {
		t.Fatal("expected telemetry client enabled=true after PATCH")
	}

	// Create room, join & approve guest, then close room -> emits session_end.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/rooms", bytes.NewBufferString(`{"title":"Telemetry Test","mode":"guest_funnel"}`)))
	var created protocol.CreateRoomResponse
	_ = json.NewDecoder(rec.Body).Decode(&created)

	joinBody, _ := json.Marshal(protocol.JoinRoomRequest{
		Token:       created.Room.Token,
		PIN:         created.Room.PIN,
		DisplayName: "Guest",
		Role:        protocol.RoleGuest,
	})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/rooms/"+created.Room.ID+"/join", bytes.NewReader(joinBody)))
	var joined protocol.JoinRoomResponse
	_ = json.NewDecoder(rec.Body).Decode(&joined)

	approveBody, _ := json.Marshal(protocol.ApproveParticipantRequest{ParticipantID: joined.Participant.ID})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/rooms/"+created.Room.ID+"/approve", bytes.NewReader(approveBody)))

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/rooms/"+created.Room.ID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE room status = %d, want 200", rec.Code)
	}

	select {
	case ev := <-rep.ch:
		if ev.Type != telemetry.EventSessionEnd || ev.Mode != telemetry.SessionModeMeetGuest {
			t.Fatalf("unexpected session_end event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for session_end telemetry event")
	}

	// Verify DO_NOT_TRACK returns 409 Conflict when trying to enable.
	lockedClient, err := telemetry.NewClient(telemetry.ClientConfig{
		DefaultEnabled: false,
		AppVersion:     "0.1.0-test",
		Getenv: func(k string) string {
			if k == "DO_NOT_TRACK" {
				return "1"
			}
			return ""
		},
	})
	if err != nil {
		t.Fatalf("locked NewClient failed: %v", err)
	}
	defer func() { _ = lockedClient.Close() }()

	lockedSrv := NewServer(ServerConfig{Telemetry: lockedClient})
	rec = httptest.NewRecorder()
	lockedSrv.ServeHTTP(rec, httptest.NewRequest(http.MethodPatch, "/api/settings/telemetry", bytes.NewBufferString(`{"enabled":true}`)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict under DO_NOT_TRACK=1, got %d (%s)", rec.Code, rec.Body.String())
	}
}

type mockFunnelController struct {
	mu      sync.Mutex
	enabled bool
	node    tailnet.Node
}

func (f *mockFunnelController) SetFunnelEnabled(_ context.Context, enabled bool) (tailnet.NodeStatus, error) {
	f.mu.Lock()
	f.enabled = enabled
	f.mu.Unlock()
	st := f.node.Status()
	st.FunnelActive = enabled
	if enabled {
		st.FunnelURL = "https://mock-host.tail123.ts.net:8443"
	}
	return st, nil
}

func TestTailnetEndpointsAndGuestFunnelIsolation(t *testing.T) {
	node := tailnet.NewLocalDevNode("funnel-host", "127.0.0.1:7443")
	mgr := NewManager(ManagerConfig{HostName: "funnel-host"})
	fc := &mockFunnelController{node: node}
	srv := NewServer(ServerConfig{
		Version: "0.1.0-test",
		Manager: mgr,
		Node:    node,
		Funnel:  fc,
	})

	// 1. Host endpoints work on ServeHTTP.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/tailnet/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/tailnet/status = %d, want 200", rec.Code)
	}
	var tsStatus protocol.TailnetStatusResponse
	if err := json.NewDecoder(rec.Body).Decode(&tsStatus); err != nil {
		t.Fatalf("decode tailnet status: %v", err)
	}
	if tsStatus.Hostname != "funnel-host" || tsStatus.BackendState != "LocalDev" {
		t.Fatalf("unexpected tailnet status: %+v", tsStatus)
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/tailnet/peers", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/tailnet/peers = %d, want 200", rec.Code)
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/tailnet/funnel", bytes.NewBufferString(`{"enabled":true}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/tailnet/funnel = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	var funnelResp protocol.TailnetStatusResponse
	_ = json.NewDecoder(rec.Body).Decode(&funnelResp)
	if !funnelResp.FunnelActive || funnelResp.FunnelURL == "" {
		t.Fatalf("expected FunnelActive=true with URL, got %+v", funnelResp)
	}

	// Create room via host mux.
	room, err := mgr.CreateRoom(protocol.CreateRoomRequest{Title: "Guest Room", Mode: protocol.RoomModeGuestFunnel})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	// 2. GuestHandler strictly isolates host-only routes while permitting guest join & sanitized health.
	guest := srv.GuestHandler()

	// Blocked host-only routes return 403 Forbidden.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/rooms"},
		{http.MethodPost, "/api/rooms"},
		{http.MethodPost, "/api/rooms/" + room.ID + "/approve"},
		{http.MethodPost, "/api/rooms/" + room.ID + "/permissions"},
		{http.MethodGet, "/api/rooms/" + room.ID + "/stats"},
		{http.MethodPost, "/api/input/panic"},
		{http.MethodGet, "/api/capture/status"},
		{http.MethodPost, "/api/capture/start"},
		{http.MethodGet, "/api/transfers"},
		{http.MethodPost, "/api/transfers"},
		{http.MethodPost, "/api/transfers/tr_1/approve"},
		{http.MethodPost, "/api/transfers/tr_1/cancel"},
		{http.MethodGet, "/api/clipboard"},
		{http.MethodPost, "/api/clipboard/sync"},
		{http.MethodGet, "/api/audit"},
		{http.MethodGet, "/api/tailnet/status"},
		{http.MethodPost, "/api/tailnet/funnel"},
		{http.MethodGet, "/api/settings/telemetry"},
	} {
		rec = httptest.NewRecorder()
		guest.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("GuestHandler %s %s = %d, want 403", tc.method, tc.path, rec.Code)
		}
	}

	// Token-authenticated guest room endpoints reject missing/bad tokens with 401.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/rooms/" + room.ID + "/meet"},
		{http.MethodGet, "/api/rooms/" + room.ID + "/chat"},
		{http.MethodPost, "/api/rooms/" + room.ID + "/chat"},
		{http.MethodGet, "/api/rooms/" + room.ID + "/clipboard"},
		{http.MethodPost, "/api/rooms/" + room.ID + "/clipboard"},
		{http.MethodGet, "/api/rooms/" + room.ID + "/transfers"},
		{http.MethodPost, "/api/rooms/" + room.ID + "/transfers"},
	} {
		rec = httptest.NewRecorder()
		guest.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("GuestHandler unauth %s %s = %d, want 401", tc.method, tc.path, rec.Code)
		}
	}

	// Sanitized guest health omits active_rooms & tailnet_ips.
	rec = httptest.NewRecorder()
	guest.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GuestHandler GET /api/health = %d, want 200", rec.Code)
	}
	var gHealth protocol.HealthResponse
	_ = json.NewDecoder(rec.Body).Decode(&gHealth)
	if gHealth.ActiveRooms != 0 || len(gHealth.TailnetIPs) != 0 || gHealth.AuthURL != "" {
		t.Fatalf("guest health leaked host metadata: %+v", gHealth)
	}

	// Guest join works with valid token + PIN.
	joinBody, _ := json.Marshal(protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         room.PIN,
		DisplayName: "External Browser Guest",
		Role:        protocol.RoleGuest,
	})
	rec = httptest.NewRecorder()
	guest.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.ID+"/join", bytes.NewReader(joinBody)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("GuestHandler POST join = %d, want 202 (%s)", rec.Code, rec.Body.String())
	}
}
