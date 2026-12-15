package signaling

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/itsarvinddev/tailconnect/internal/overlay"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
)

type shapeReportingDriver struct {
	overlay.NoopDriver
	mu      sync.Mutex
	onShape func(protocol.CursorShapeEvent)
}

func (d *shapeReportingDriver) SetCursorShapeCallback(fn func(protocol.CursorShapeEvent)) {
	d.mu.Lock()
	d.onShape = fn
	d.mu.Unlock()
}

func (d *shapeReportingDriver) report(ev protocol.CursorShapeEvent) {
	d.mu.Lock()
	fn := d.onShape
	d.mu.Unlock()
	fn(ev)
}

type sentCursorShape struct {
	roomID, peerID, shape string
}

type cursorShapeHarness struct {
	s      *Server
	driver *shapeReportingDriver
	mu     sync.Mutex
	sent   []sentCursorShape
}

func newCursorShapeHarness(t *testing.T) *cursorShapeHarness {
	t.Helper()
	h := &cursorShapeHarness{driver: &shapeReportingDriver{}}
	ov := overlay.NewManager(h.driver)
	t.Cleanup(func() { _ = ov.Close() })
	h.s = NewServer(ServerConfig{
		Manager: NewManager(ManagerConfig{HostName: "cursor-test"}),
		Node:    tailnet.NewLocalDevNode("cursor-test", "127.0.0.1:0"),
		Overlay: ov,
	})
	t.Cleanup(func() { _ = h.s.Close() })
	// Deliveries are driven explicitly below so the test is deterministic.
	ov.SetCursorShapeHandler(nil)
	h.s.cursorShapes.send = func(_ context.Context, roomID, peerID string, raw []byte) {
		var msg protocol.ControlMessage
		if err := json.Unmarshal(raw, &msg); err != nil || msg.Kind != "cursor_shape" || msg.CursorShape == nil {
			t.Errorf("unexpected cursor message %s", raw)
			return
		}
		h.mu.Lock()
		h.sent = append(h.sent, sentCursorShape{roomID, peerID, msg.CursorShape.Shape})
		h.mu.Unlock()
	}
	return h
}

func (h *cursorShapeHarness) take() []sentCursorShape {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.sent
	h.sent = nil
	return out
}

func peersReached(sent []sentCursorShape) map[string]string {
	out := make(map[string]string, len(sent))
	for _, m := range sent {
		out[m.peerID] = m.shape
	}
	return out
}

func TestCursorShapeSentOnChangeToApprovedOnly(t *testing.T) {
	h := newCursorShapeHarness(t)
	ctx := t.Context()
	room, err := h.s.manager.CreateRoom(protocol.CreateRoomRequest{Title: "R", Mode: protocol.RoomModeGuestFunnel})
	if err != nil {
		t.Fatal(err)
	}
	controller := approvedClipboardPeer(t, h.s, room, "Controller", true)
	observer := approvedClipboardPeer(t, h.s, room, "Observer", false)
	pending, err := h.s.manager.RequestJoin(room.ID, protocol.JoinRoomRequest{Token: room.Token, PIN: room.PIN, DisplayName: "Waiting", Role: protocol.RoleGuest}, "")
	if err != nil {
		t.Fatal(err)
	}

	h.s.publishCursorShape(ctx, protocol.CursorShapeEvent{Shape: "text"})
	got := peersReached(h.take())
	if got[controller.ID] != "text" || got[observer.ID] != "text" {
		t.Fatalf("approved viewers not reached: %v", got)
	}
	if _, ok := got[pending.ID]; ok {
		t.Fatal("cursor shape reached an unapproved participant")
	}

	h.s.publishCursorShape(ctx, protocol.CursorShapeEvent{Shape: "text"})
	if again := h.take(); len(again) != 0 {
		t.Fatalf("unchanged shape re-sent: %v", again)
	}

	h.s.publishCursorShape(ctx, protocol.CursorShapeEvent{Shape: "url(x)"})
	got = peersReached(h.take())
	if got[controller.ID] != "default" || len(got) == 0 {
		t.Fatalf("unknown shape not sent as default: %v", got)
	}
	if _, ok := got[pending.ID]; ok {
		t.Fatal("cursor shape reached an unapproved participant")
	}

	// A pending participant connecting gets nothing; an approved one gets
	// the current shape exactly once.
	h.driver.report(protocol.CursorShapeEvent{Shape: "pointer"})
	h.s.sendCursorShapeOnJoin(ctx, room.ID, pending.ID)
	if leaked := h.take(); len(leaked) != 0 {
		t.Fatalf("join sent shape to unapproved participant: %v", leaked)
	}
	h.s.sendCursorShapeOnJoin(ctx, room.ID, observer.ID)
	if joined := h.take(); len(joined) != 1 || joined[0].peerID != observer.ID || joined[0].shape != "pointer" {
		t.Fatalf("join delivery = %v", joined)
	}
	h.s.publishCursorShape(ctx, protocol.CursorShapeEvent{Shape: "pointer"})
	if got := peersReached(h.take()); got[observer.ID] != "" || got[controller.ID] != "pointer" {
		t.Fatalf("after join only the stale viewer should update: %v", got)
	}
}

func TestCursorShapeNotSentWithoutActiveControl(t *testing.T) {
	h := newCursorShapeHarness(t)
	room, err := h.s.manager.CreateRoom(protocol.CreateRoomRequest{Title: "R", Mode: protocol.RoomModeGuestFunnel})
	if err != nil {
		t.Fatal(err)
	}
	viewer := approvedClipboardPeer(t, h.s, room, "Viewer", false)
	h.driver.report(protocol.CursorShapeEvent{Shape: "pointer"})
	h.s.sendCursorShapeOnJoin(t.Context(), room.ID, viewer.ID)
	h.s.publishCursorShape(t.Context(), protocol.CursorShapeEvent{Shape: "text"})
	if sent := h.take(); len(sent) != 0 {
		t.Fatalf("shape sent while nobody controls the host: %v", sent)
	}
}

func TestCaptureStatusReportsCursorShape(t *testing.T) {
	h := newCursorShapeHarness(t)
	status := func() map[string]any {
		r := httptest.NewRequest(http.MethodGet, "http://localhost/api/capture/status", nil)
		r.RemoteAddr = "127.0.0.1:5000"
		w := httptest.NewRecorder()
		h.s.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got, ok := status()["cursor_shape"]; !ok || got != "" {
		t.Fatalf("cursor_shape before any report = %v (present %v)", got, ok)
	}
	h.driver.report(protocol.CursorShapeEvent{Shape: "vertical-text"})
	if got := h.s.currentCursorShapeName(); got != "default" {
		t.Fatalf("currentCursorShapeName = %q, want default", got)
	}
	h.driver.report(protocol.CursorShapeEvent{Shape: "ew-resize"})
	if got := status()["cursor_shape"]; got != "ew-resize" {
		t.Fatalf("cursor_shape = %v", got)
	}
}

func TestCursorShapeOnlyDefaultWhileDesktopCursorBlocked(t *testing.T) {
	h := newCursorShapeHarness(t)
	h.s.secureDesktop = &cursorSessionFixture{}
	room, err := h.s.manager.CreateRoom(protocol.CreateRoomRequest{Title: "R", Mode: protocol.RoomModeGuestFunnel})
	if err != nil {
		t.Fatal(err)
	}
	controller := approvedClipboardPeer(t, h.s, room, "Controller", true)
	h.s.publishCursorShape(t.Context(), protocol.CursorShapeEvent{Shape: "text", ImagePNG: "AAAA"})
	if got := peersReached(h.take()); got[controller.ID] != "default" {
		t.Fatalf("blocked desktop delivered %v", got)
	}
	h.driver.report(protocol.CursorShapeEvent{Shape: "text"})
	h.s.sendCursorShapeOnJoin(t.Context(), room.ID, controller.ID)
	if sent := h.take(); len(sent) != 0 {
		t.Fatalf("blocked desktop join delivered %v", sent)
	}
}
