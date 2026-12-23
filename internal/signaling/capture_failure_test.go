package signaling

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

func queuedErrors(client *wsClient) []protocol.ErrorResponse {
	var out []protocol.ErrorResponse
	for {
		select {
		case message := <-client.send:
			if message.env != nil && message.env.Type == protocol.SignalError {
				var e protocol.ErrorResponse
				_ = json.Unmarshal(message.env.Payload, &e)
				out = append(out, e)
			}
		default:
			return out
		}
	}
}

func TestFailedHostCaptureEndsTheShareAndTellsTheRoom(t *testing.T) {
	s, c := newAdaptiveServer(t)
	room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{Title: "meeting", Mode: protocol.RoomModeGuestFunnel})
	if err != nil {
		t.Fatal(err)
	}
	viewer := approvedClipboardPeer(t, s, room, "Viewer", false)
	client := captureClipboardClient(t, s, room.ID, viewer.ID)
	start := func() {
		t.Helper()
		if err := s.startCapture(protocol.StartCaptureRequest{RoomID: room.ID, TargetFPS: 30}, false); err != nil {
			t.Fatal(err)
		}
	}
	start()
	staleRun := s.captureRun
	start()
	s.setRoomScreenShare(t.Context(), room.ID, hostParticipantID, true, false)
	queuedErrors(client)

	s.endFailedHostCapture(staleRun, room.ID, "old failure")
	if !c.IsRunning() || len(queuedErrors(client)) != 0 {
		t.Fatal("a failure from a replaced capture ended the current share")
	}

	opts, _ := c.lastStart()
	opts.OnCaptureFailed("The screen could not be captured.")
	deadline := time.Now().Add(5 * time.Second)
	var got []protocol.ErrorResponse
	for len(got) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
		got = queuedErrors(client)
	}
	if len(got) != 1 || got[0].Error != "The screen could not be captured." || got[0].Code != "capture_failed" {
		t.Fatalf("viewer was told %+v", got)
	}
	if c.IsRunning() {
		t.Fatal("failed capture is still running")
	}
}

type scriptedCapturer struct {
	fakeCapturer
	onStart func(capture.CaptureOptions)
}

func (c *scriptedCapturer) Start(ctx context.Context, opts capture.CaptureOptions) error {
	err := c.fakeCapturer.Start(ctx, opts)
	go c.onStart(opts)
	return err
}

func startMemberShare(t *testing.T, onStart func(capture.CaptureOptions)) (*scriptedCapturer, *httptest.ResponseRecorder) {
	t.Helper()
	remote := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(remote.Close)
	c := &scriptedCapturer{onStart: onStart}
	s := NewServer(ServerConfig{
		Version:   "0.1.0-test",
		Manager:   NewManager(ManagerConfig{HostName: "member"}),
		Node:      nodeReturning(ownerLogin),
		Capturer:  c,
		EnableRTC: true,
	})
	t.Cleanup(func() { _ = s.Close() })
	req := httptest.NewRequest(http.MethodPost, remote.URL+"/api/local/share/start",
		bytes.NewBufferString(`{"room_id":"rm_1","participant_id":"p_1","token":"tok"}`))
	req.RemoteAddr = "127.0.0.1:5000"
	w := httptest.NewRecorder()
	s.handleLocalShareStart(w, req)
	return c, w
}

func TestMemberShareWithoutAPictureFailsInsteadOfGuessingACodec(t *testing.T) {
	previous := localShareFirstFrameTimeout
	localShareFirstFrameTimeout = 50 * time.Millisecond
	t.Cleanup(func() { localShareFirstFrameTimeout = previous })
	c, w := startMemberShare(t, func(capture.CaptureOptions) {})
	if w.Code != http.StatusGatewayTimeout || !strings.Contains(w.Body.String(), "capture_timeout") {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
	if c.IsRunning() {
		t.Fatal("capture left running after the timeout")
	}
}

func TestMemberShareReportsWhyCaptureFailed(t *testing.T) {
	c, w := startMemberShare(t, func(o capture.CaptureOptions) { o.OnCaptureFailed("no picture today") })
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "no picture today") || c.IsRunning() {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
}

func TestMemberShareWaitsForASlowFirstFrame(t *testing.T) {
	_, w := startMemberShare(t, func(o capture.CaptureOptions) {
		time.Sleep(1700 * time.Millisecond)
		o.OnVideoFrame(capture.VideoFrame{Codec: "h264", Data: []byte{0, 0, 0, 1, 0x65}, KeyFrame: true})
	})
	if !strings.Contains(w.Body.String(), "remote_ws_failed") {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
}
