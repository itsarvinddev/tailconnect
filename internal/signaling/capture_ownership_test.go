package signaling

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
)

func TestHostCaptureBelongsToOneMeeting(t *testing.T) {
	s, c := newAdaptiveServer(t)
	newRoom := func() string {
		r, err := s.manager.CreateRoom(protocol.CreateRoomRequest{Title: "meeting", Mode: protocol.RoomModeGuestFunnel})
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	owner, other := newRoom(), newRoom()
	request := func(room string, stop bool) int {
		w := httptest.NewRecorder()
		payload := `{"room_id":"` + room + `"}`
		if !stop {
			payload = `{"room_id":"` + room + `","target_fps":30}`
		}
		r := httptest.NewRequest("POST", "/", strings.NewReader(payload))
		if stop {
			s.handleCaptureStop(w, r)
		} else {
			s.handleCaptureStart(w, r)
		}
		return w.Code
	}
	if request(owner, false) != 200 || !c.IsRunning() {
		t.Fatal("owner could not capture")
	}
	if s.snapshotRoomShareState(owner).ActiveSharerID != "p_host" || s.snapshotRoomShareState(other).ActiveSharerID != "" {
		t.Fatal("unrelated room sees a share")
	}
	if request(other, false) != 409 || request(other, true) != 409 || !c.IsRunning() {
		t.Fatal("another window interrupted capture")
	}
	s.applyManualQualityOverride(other, "saver", time.Now())
	if len(c.starts) != 1 {
		t.Fatal("unrelated room reconfigured encoder")
	}
	if request(owner, true) != 200 || c.IsRunning() {
		t.Fatal("owner could not stop capture")
	}
}

func TestMemberCaptureIsNotAHostCapture(t *testing.T) {
	s, c := newAdaptiveServer(t)
	if err := s.startCapture(protocol.StartCaptureRequest{TargetFPS: 30}, false); err != nil {
		t.Fatal(err)
	}
	// Simulate the running capture belonging to a member with a previous
	// host capture request still cached by the desktop.
	s.localShareCount.Add(1)
	defer s.localShareCount.Add(-1)
	if s.buildCaptureStatus(context.Background()).Streaming || s.hostCaptureFor("unrelated") {
		t.Fatal("reported joined share as host")
	}
	s.tuneNativeCapture(rtc.Profile720p15, time.Now(), true)
	if err := s.startCapture(protocol.StartCaptureRequest{TargetFPS: 60}, false); err == nil || len(c.starts) != 1 {
		t.Fatal("host replaced or retuned a joined share")
	}
	w := httptest.NewRecorder()
	s.handleCaptureStop(w, httptest.NewRequest("POST", "/", nil))
	if w.Code != 409 || !c.IsRunning() {
		t.Fatal("host stopped member capture")
	}
}

func TestCameraOffStateReachesMeetingViewers(t *testing.T) {
	b, err := json.Marshal(protocol.MeetParticipant{ID: "p_host"})
	if err != nil || !strings.Contains(string(b), `"cam_on":false`) || !strings.Contains(string(b), `"mic_on":false`) {
		t.Fatalf("off flags need to be explicit to remove stale tracks: %s", b)
	}
}

func TestClosedWindowStopsOnlyItsNativeMeetingShare(t *testing.T) {
	s, c := newAdaptiveServer(t)
	room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{Title: "meeting", Mode: protocol.RoomModeGuestFunnel})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.startCapture(protocol.StartCaptureRequest{RoomID: room.ID, TargetFPS: 30}, false); err != nil {
		t.Fatal(err)
	}
	s.stopAbandonedHostCapture("unrelated")
	if !c.IsRunning() {
		t.Fatal("closed window stopped another room")
	}
	client := &wsClient{roomID: room.ID, participantID: rtc.HostMeetPeerID}
	s.hub.register(client)
	s.stopAbandonedHostCapture(room.ID)
	if !c.IsRunning() {
		t.Fatal("a reconnected host lost its screen")
	}
	s.hub.unregister(client)
	s.stopAbandonedHostCapture(room.ID)
	if c.IsRunning() {
		t.Fatal("native capture still running after host window closed")
	}
}

func TestCameraAudienceLimitFollowsRemoteViewers(t *testing.T) {
	direct := rtc.QualityStats{PeerID: "viewer", RTTMillis: 10}
	if cameraAudienceLimit([]rtc.QualityStats{direct}) != "" {
		t.Fatal("limited a healthy direct path")
	}
	relay := rtc.QualityStats{PeerID: "guest", RelayedViaDERP: true}
	if cameraAudienceLimit([]rtc.QualityStats{direct, relay}) != "limited" {
		t.Fatal("relay not accounted for")
	}
	if cameraAudienceLimit([]rtc.QualityStats{relay, {RTTMillis: 280}}) != "poor" {
		t.Fatal("poor path masked by relay")
	}
}

// A capture backend can accept the display but reject a requested encoder
// mode. A manual change must keep the working share and its original room.
type limitedHostCapturer struct {
	fakeCapturer
}

func (c *limitedHostCapturer) Start(ctx context.Context, opts capture.CaptureOptions) error {
	if opts.TargetFPS > 60 {
		return errors.New("unsupported capture rate")
	}
	return c.fakeCapturer.Start(ctx, opts)
}

func TestHostQualityFailureKeepsTheWorkingDisplay(t *testing.T) {
	c := &limitedHostCapturer{}
	s := NewServer(ServerConfig{
		Version: "test", Manager: NewManager(ManagerConfig{HostName: "limited-host"}),
		Node: nodeReturning(ownerLogin), Capturer: c, EnableRTC: true,
	})
	t.Cleanup(func() { _ = s.Close() })
	room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{Title: "meeting", Mode: protocol.RoomModeGuestFunnel})
	if err != nil {
		t.Fatal(err)
	}
	req := protocol.StartCaptureRequest{RoomID: room.ID, DisplayID: "display-0", TargetFPS: 30, BitrateKbps: 6000}
	if err := s.startCapture(req, false); err != nil {
		t.Fatal(err)
	}
	s.applyManualQualityOverride(room.ID, "ultra", time.Now())
	if !c.IsRunning() || !s.hostCaptureFor(room.ID) {
		t.Fatal("a rejected preset stopped the live share")
	}
	opts, ok := c.lastStart()
	if !ok || opts.TargetFPS != 30 || opts.DisplayID != "display-0" {
		t.Fatal("previous capture settings were not restored")
	}
	s.tuneNativeCaptureForRoom(room.ID, rtc.ProfileUltra120, time.Now().Add(time.Minute), false)
	if len(c.starts) != 2 {
		t.Fatal("the rejected mode interrupted the restored stream again")
	}
	stats := s.viewerQualityStats(room.ID, rtc.QualityStats{})
	if stats.TargetFPS != 30 || !stats.QualityBounded {
		t.Fatalf("viewer was shown an unsupported target: %+v", stats)
	}
}

type codecLimitedHost struct {
	fakeCapturer
}

func (c *codecLimitedHost) Start(ctx context.Context, opts capture.CaptureOptions) error {
	if opts.Codec != "vp8" {
		return errors.New("unsupported codec")
	}
	return c.fakeCapturer.Start(ctx, opts)
}

func TestCodecReconfigurationKeepsWorkingShare(t *testing.T) {
	c := &codecLimitedHost{}
	s := NewServer(ServerConfig{Version: "test", Manager: NewManager(ManagerConfig{HostName: "codec-host"}),
		Node: nodeReturning(ownerLogin), Capturer: c, EnableRTC: true})
	t.Cleanup(func() { _ = s.Close() })
	req := protocol.StartCaptureRequest{RoomID: "owner", DisplayID: "display-0", Codec: "vp8", TargetFPS: 30, BitrateKbps: 6000}
	if err := s.startCapture(req, false); err != nil {
		t.Fatal(err)
	}
	off := false
	s.reconcileStreamPreferences("other", &protocol.StreamPreferences{PreferredCodec: "h264", NativeResolution: &off})
	if s.streamPrefCodec != "" || !s.desiredNativeResolution() || len(c.starts) != 1 {
		t.Fatal("an unrelated meeting changed the encoder")
	}
	s.reconcileStreamPreferences("owner", &protocol.StreamPreferences{PreferredCodec: "h264"})
	opts, ok := c.lastStart()
	if !ok || opts.Codec != "vp8" || !s.hostCaptureFor("owner") {
		t.Fatal("codec change lost the screen share")
	}
}
