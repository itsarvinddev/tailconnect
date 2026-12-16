package signaling

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
)

func queuedRungs(client *wsClient) []publisherRungPayload {
	var rungs []publisherRungPayload
	for {
		select {
		case message := <-client.send:
			if message.env != nil && message.env.Type == protocol.SignalQualityOverride {
				var rung publisherRungPayload
				_ = json.Unmarshal(message.env.Payload, &rung)
				rungs = append(rungs, rung)
			}
		default:
			return rungs
		}
	}
}

func addViewer(t *testing.T, s *Server, roomID, peerID string) {
	t.Helper()
	peer, err := rtc.NewPionPeerSession(rtc.PionPeerConfig{PeerID: peerID})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = peer.Close() })
	offer, err := peer.CreateOffer(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.rtc.HandleOffer(t.Context(), roomID, peerID, offer); err != nil {
		t.Fatal(err)
	}
}

// A member who shares publishes as p_share_<member>. The room's rung must
// reach that publisher, not only the host's own browser publisher.
func TestMemberScreenPublisherIsSentTheRoomRung(t *testing.T) {
	s, _ := newAdaptiveServer(t)
	s.stopAdaptiveLoop()
	room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{Title: "meeting", Mode: protocol.RoomModeGuestFunnel})
	if err != nil {
		t.Fatal(err)
	}
	sharer := approvedClipboardPeer(t, s, room, "Sharer", false)
	viewer := approvedClipboardPeer(t, s, room, "Viewer", false)
	publisherID := rtc.PeerScreenPublisherPrefix + sharer.ID

	if got := s.roomScreenPublisher(room.ID); got != "" {
		t.Fatalf("nobody is sharing, got publisher %q", got)
	}
	publisher := captureClipboardClient(t, s, room.ID, publisherID)
	hostPublisher := captureClipboardClient(t, s, room.ID, rtc.HostScreenPublisherID)
	if got := s.roomScreenPublisher(room.ID); got != "" {
		t.Fatalf("a connected socket is not a share, got %q", got)
	}
	s.setRoomScreenShare(context.Background(), room.ID, sharer.ID, true, false)
	if got := s.roomScreenPublisher(room.ID); got != publisherID {
		t.Fatalf("active sharer's publisher: got %q want %q", got, publisherID)
	}
	queuedRungs(publisher)

	addViewer(t, s, room.ID, viewer.ID)
	s.evaluateAdaptive()
	rungs := queuedRungs(publisher)
	if len(rungs) != 1 || rungs[0].Profile != rtc.Profile4K60.Name || rungs[0].NativeProfile != rtc.Profile4K60.Name || rungs[0].BitrateKbps != rtc.Profile4K60.BitrateKbps {
		t.Fatalf("member publisher must get the room rung, got %+v", rungs)
	}
	if got := queuedRungs(hostPublisher); len(got) != 0 {
		t.Fatalf("the rung went to the host publisher: %+v", got)
	}
	// Steady: nothing is repeated before the interval.
	s.evaluateAdaptive()
	if got := queuedRungs(publisher); len(got) != 0 {
		t.Fatalf("steady rung repeated early: %+v", got)
	}

	// A viewer's preset for the room reaches the member publisher at once. A
	// 120 Hz viewer lifts the rung for a desktop-app publisher, while the
	// fields a browser applies stay within what a browser captures.
	s.noteViewerRefresh(room.ID, viewer.ID, rtc.RefreshHz120)
	if applied := s.applyManualQualityOverride(room.ID, "ultra", time.Now()); applied != "ultra" {
		t.Fatalf("applied %q", applied)
	}
	rungs = queuedRungs(publisher)
	if len(rungs) != 1 || rungs[0].NativeProfile != rtc.ProfileUltra120.Name ||
		rungs[0].Profile != rtc.Profile4K60.Name || rungs[0].TargetFPS != rtc.RefreshHz60 {
		t.Fatalf("ultra for a member publisher: %+v", rungs)
	}
	// The viewer is told the room's rung, not a browser cap that may not apply.
	if got := s.viewerQualityStats(room.ID, rtc.QualityStats{}); got.TargetFPS != 120 || got.QualityProfile != rtc.ProfileUltra120.Name {
		t.Fatalf("viewer stats for a member share: %+v", got)
	}

	// When the member stops, the publisher is no longer addressed.
	s.setRoomScreenShare(context.Background(), room.ID, sharer.ID, false, false)
	if got := s.roomScreenPublisher(room.ID); got != "" {
		t.Fatalf("stopped share still has publisher %q", got)
	}
}

// A new sharer is told the rung at once, not at the next repeat.
func TestPublisherRungIsResentWhenTheSharerChanges(t *testing.T) {
	s, _ := newAdaptiveServer(t)
	s.stopAdaptiveLoop()
	now := time.Now()
	s.decideAdaptive("room", []rtc.QualityStats{{PeerID: "p_viewer", RTTMillis: 8}}, now)
	s.sendPublisherRung("room", "p_share_a", rtc.Profile4K60, now)
	if s.publisherRungDueFor("room", "p_share_a", now.Add(time.Second)) {
		t.Fatal("the same publisher must not be told again early")
	}
	if !s.publisherRungDueFor("room", "p_share_b", now.Add(time.Second)) {
		t.Fatal("a new sharer must be told the rung at once")
	}
	if !s.publisherRungDueFor("room", rtc.HostScreenPublisherID, now.Add(time.Second)) {
		t.Fatal("a share returning to the host must be told the rung at once")
	}
}

// The desktop app of a member who shares follows its uplink, and the room's
// rung (the viewers' paths) is a ceiling on it.
func TestNativeMemberShareIsBoundedByTheRoomRung(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	direct := rtc.QualityStats{ICEState: "connected", RTTMillis: 10}

	q := newLocalShareQuality(120)
	profile, _ := q.decide(direct, now)
	if profile.Name != rtc.ProfileUltra120.Name || profile.TargetFPS != 120 {
		t.Fatalf("a strong link must reach 120 fps, got %+v", profile)
	}
	q.markApplied(profile)

	// The host's message for a member publisher: browser fields capped at
	// 60 fps, the real rung in native_profile. The desktop app reads the latter.
	strong := publisherRungPayload{NativeProfile: rtc.ProfileUltra120.Name}
	strong.Profile = browserPublisherRung(rtc.ProfileUltra120).Name
	raw, _ := json.Marshal(strong)
	var got publisherRungPayload
	if err := json.Unmarshal(raw, &got); err != nil || got.Profile != rtc.Profile4K60.Name {
		t.Fatalf("payload round trip: %+v err=%v", got, err)
	}
	if !q.noteDownstreamRung([]string{got.NativeProfile, got.Profile}, now.Add(time.Second)) {
		t.Fatal("room rung rejected")
	}
	if profile, _ = q.decide(direct, now.Add(3*time.Second)); profile.Name != rtc.ProfileUltra120.Name || profile.TargetFPS != 120 {
		t.Fatalf("120 fps capture was capped to the browser rung: %+v", profile)
	}

	// A viewer behind TURN: the host's ladder drops the room to 1080p30 and
	// the uplink follows at the next step, however good the uplink is.
	q.noteDownstreamRung([]string{rtc.Profile1080p30.Name, rtc.Profile1080p30.Name}, now.Add(4*time.Second))
	select {
	case <-q.kick:
	default:
		t.Fatal("a lower room rung must not wait for the next tick")
	}
	profile, apply := q.decide(direct, now.Add(4*time.Second))
	if !apply || profile.Name != rtc.Profile1080p30.Name {
		t.Fatalf("relayed viewer must bound the uplink, got %+v apply=%v", profile, apply)
	}
	q.markApplied(profile)

	// An older host sends only the protocol field.
	q.noteDownstreamRung([]string{"", rtc.Profile720p15.Name}, now.Add(5*time.Second))
	if profile, _ = q.decide(direct, now.Add(5*time.Second)); profile.Name != rtc.Profile720p15.Name {
		t.Fatalf("protocol-only rung: %+v", profile)
	}
	// Names this build does not know are ignored rather than misread.
	if q.noteDownstreamRung([]string{"8k_240", ""}, now.Add(6*time.Second)) {
		t.Fatal("unknown rung accepted")
	}

	// Without viewers the host stops repeating the rung and the ceiling lapses.
	if profile, _ = q.decide(direct, now.Add(5*time.Second+localShareDownstreamTTL)); profile.Name != rtc.ProfileUltra120.Name {
		t.Fatalf("stale room rung still applied: %+v", profile)
	}
}

// Neither the room nor the path raises the rung above a preset the sharer
// chose, and a preset above the room's rung is reported as bounded.
func TestRoomRungNeverRaisesTheSharersPreset(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	direct := rtc.QualityStats{ICEState: "connected", RTTMillis: 10}

	q := newLocalShareQuality(120)
	q.setOverride("low", now)
	q.noteDownstreamRung([]string{rtc.ProfileUltra120.Name}, now)
	profile, _ := q.decide(direct, now.Add(3*time.Second))
	if profile.Name != rtc.Profile720p15.Name {
		t.Fatalf("room rung raised the sharer's preset to %s", profile.Name)
	}
	q.markApplied(profile)
	if snap := q.snapshot(); snap.bounded || snap.override != "low" {
		t.Fatalf("a preset that is in force is not bounded: %+v", snap)
	}

	q = newLocalShareQuality(120)
	q.setOverride("ultra", now)
	q.noteDownstreamRung([]string{rtc.Profile1080p30.Name}, now)
	profile, _ = q.decide(direct, now.Add(3*time.Second))
	if profile.Name != rtc.Profile1080p30.Name {
		t.Fatalf("ultra against a 1080p30 room: %+v", profile)
	}
	q.markApplied(profile)
	if snap := q.snapshot(); !snap.bounded || snap.override != "ultra" || snap.profile.Name != rtc.Profile1080p30.Name {
		t.Fatalf("bounded preset must be reported: %+v", snap)
	}
}

// The bandwidth the viewers measured (forwarded REMB) bounds the uplink. The
// publisher's own send rate is never an input.
func TestLocalShareQualityUsesTheForwardedEstimate(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	direct := rtc.QualityStats{ICEState: "connected", RTTMillis: 10}

	q := newLocalShareQuality(60)
	profile, _ := q.decide(direct, now)
	q.markApplied(profile)
	q.noteAvailableBitrate(1.8e6, now.Add(time.Second))
	select {
	case <-q.kick:
	default:
		t.Fatal("an estimate below the encoder's rate must not wait for the tick")
	}
	if profile, _ = q.decide(direct, now.Add(3*time.Second)); profile.Name != rtc.Profile720p15.Name {
		t.Fatalf("1.8 Mbps available: %+v", profile)
	}
	// The estimate expires; the upgrade then follows the ladder's hold.
	if profile, _ = q.decide(direct, now.Add(30*time.Second)); profile.Name != rtc.Profile720p15.Name {
		t.Fatalf("recovery must wait for the upgrade hold, got %s", profile.Name)
	}
	if profile, _ = q.decide(direct, now.Add(60*time.Second)); profile.Name != rtc.Profile4K60.Name {
		t.Fatalf("stale estimate still applied: %+v", profile)
	}

	q = newLocalShareQuality(120)
	q.decide(direct, now)
	q.setOverride("ultra", now.Add(time.Second))
	q.noteAvailableBitrate(5e6, now.Add(2*time.Second))
	if profile, _ = q.decide(direct, now.Add(4*time.Second)); profile.Name != rtc.Profile1080p30.Name {
		t.Fatalf("ultra with 5 Mbps available: %+v", profile)
	}
	q.noteAvailableBitrate(-1, now)
	q.noteAvailableBitrate(1e12, now)
	if q.availableKbps != 5000 {
		t.Fatalf("implausible estimates must be ignored, got %d", q.availableKbps)
	}
}

func TestLocalShareStartsOnAConservativeRung(t *testing.T) {
	// 120 fps is the ceiling the ladder may reach, not the rate to start on.
	q := newLocalShareQuality(120)
	if start := q.startProfile(); start.Name != rtc.Profile1080p30.Name || start.TargetFPS != 30 || start.BitrateKbps != 6000 {
		t.Fatalf("automatic start: %+v", start)
	}
	q.setOverride("ultra", time.Now())
	if start := q.startProfile(); start.Name != rtc.Profile1080p30.Name {
		t.Fatalf("a high preset still starts conservatively: %+v", start)
	}
	// A lower preset is the sharer's choice and is where capture starts.
	q.setOverride("low", time.Now())
	if start := q.startProfile(); start.Name != rtc.Profile720p15.Name || start.TargetFPS != 15 {
		t.Fatalf("low preset start: %+v", start)
	}
	q = newLocalShareQuality(24)
	if start := q.startProfile(); start.TargetFPS != 24 {
		t.Fatalf("start must stay within the requested rate, got %d", start.TargetFPS)
	}
}

// restartOnlyCapturer has no live tuning, like X11 ffmpeg and the Windows
// ffmpeg fallback. failBitrate makes Start refuse that bitrate.
type restartOnlyCapturer struct {
	fakeCapturer
	failBitrate   int
	failAll       bool
	onStart       func()
	displayServer string
}

func (c *restartOnlyCapturer) Capabilities(ctx context.Context) capture.CaptureCapabilities {
	caps := c.fakeCapturer.Capabilities(ctx)
	if c.displayServer != "" {
		caps.DisplayServer = c.displayServer
	}
	return caps
}

func (c *restartOnlyCapturer) Start(ctx context.Context, opts capture.CaptureOptions) error {
	if c.onStart != nil {
		c.onStart()
	}
	if c.failAll || (c.failBitrate != 0 && opts.BitrateKbps == c.failBitrate) {
		c.mu.Lock()
		c.running = false
		c.mu.Unlock()
		return errors.New("encoder refused the settings")
	}
	return c.fakeCapturer.Start(ctx, opts)
}

func (c *restartOnlyCapturer) startCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.starts)
}

type localShareFixture struct {
	s        *Server
	pub      *localScreenPublisher
	path     rtc.QualityStats
	havePath bool
}

// newLocalShare registers a running member share on s the way a start does:
// capture on the conservative starting rung, with its options kept.
func newLocalShare(t *testing.T, capturer capture.Capturer) *localShareFixture {
	t.Helper()
	s := NewServer(ServerConfig{
		Version:   "0.1.0-test",
		Manager:   NewManager(ManagerConfig{HostName: "member"}),
		Node:      nodeReturning(ownerLogin),
		Capturer:  capturer,
		EnableRTC: true,
	})
	t.Cleanup(func() { _ = s.Close() })
	s.stopAdaptiveLoop()

	ctx, cancel := context.WithCancel(context.Background())
	f := &localShareFixture{s: s}
	pub := &localScreenPublisher{
		roomID:        "room",
		participantID: "me",
		displayID:     "display-0",
		codec:         "vp8",
		ctx:           ctx,
		cancel:        cancel,
		done:          make(chan struct{}),
		quality:       newLocalShareQuality(120),
	}
	pub.path = func() (rtc.QualityStats, bool) { return f.path, f.havePath }
	start := pub.quality.startProfile()
	pub.captureOpts = capture.CaptureOptions{
		DisplayID:    "display-0",
		TargetFPS:    start.TargetFPS,
		BitrateKbps:  start.BitrateKbps,
		Codec:        "auto",
		OnVideoFrame: func(capture.VideoFrame) {},
		OnAudioFrame: func(capture.AudioFrame) {},
	}
	if err := capturer.Start(context.Background(), pub.captureOpts); err != nil {
		t.Fatal(err)
	}
	pub.quality.markApplied(start)
	s.localShareCount.Add(1)
	pub.onClose = func() { s.localShareCount.Add(-1) }
	s.localShareMu.Lock()
	s.localShare = pub
	s.localShareMu.Unlock()
	f.pub = pub
	return f
}

func (f *localShareFixture) setPath(st rtc.QualityStats) {
	st.ICEState = "connected"
	f.path, f.havePath = st, true
}

// choose posts a preset as the sharing window does.
func (f *localShareFixture) choose(t *testing.T, body string) (int, localShareStatusResponse, protocol.ErrorResponse) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7443/api/local/share/quality", bytes.NewBufferString(body))
	req.RemoteAddr = "127.0.0.1:50000"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.s.handleLocalShareQuality(rec, req)
	var status localShareStatusResponse
	var failure protocol.ErrorResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
			t.Fatal(err)
		}
	} else {
		_ = json.Unmarshal(rec.Body.Bytes(), &failure)
	}
	return rec.Code, status, failure
}

// step runs one automatic ladder step, as the quality loop does.
func (f *localShareFixture) step(at time.Time) {
	f.s.localShareOpMu.Lock()
	f.s.evaluateLocalShareQuality(f.pub, at)
	f.s.localShareOpMu.Unlock()
}

// A backend without live tuning used to answer 200 and change nothing. The
// sharer's own choice now restarts capture once, on the same callbacks.
func TestPresetRestartsACaptureThatCannotBeTuned(t *testing.T) {
	capturer := &restartOnlyCapturer{}
	f := newLocalShare(t, capturer)
	f.setPath(rtc.QualityStats{RTTMillis: 10})

	code, status, _ := f.choose(t, `{"room_id":"room","participant_id":"me","quality":"high"}`)
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	opts, _ := capturer.lastStart()
	if capturer.startCount() != 2 || opts.TargetFPS != 60 || opts.BitrateKbps != rtc.Profile4K60.BitrateKbps ||
		opts.MaxWidth != 3840 || opts.DisplayID != "display-0" || opts.OnVideoFrame == nil || opts.OnAudioFrame == nil {
		t.Fatalf("capture must restart once on the chosen rung with the share's callbacks: starts=%d %+v", capturer.startCount(), opts)
	}
	if status.QualityProfile != rtc.Profile4K60.Name || status.QualityOverride != "high" || status.QualityBounded ||
		status.TargetFPS != 60 || status.QualityAdaptive == nil || *status.QualityAdaptive || status.QualityPending {
		t.Fatalf("status must describe the encoder: %+v", status)
	}
	// Choosing what already runs costs nothing.
	if code, _, _ = f.choose(t, `{"quality":"high"}`); code != http.StatusOK || capturer.startCount() != 2 {
		t.Fatalf("re-selecting the running preset restarted capture: code=%d starts=%d", code, capturer.startCount())
	}
}

// Automatic steps restart a capture that cannot be tuned in place only to go
// down: after the ladder has wanted less for localShareStepDownHold, at most
// once every localShareStepDownInterval, and never back up. A link slower than
// the starting rung would otherwise queue video until no frame arrived whole.
func TestAutomaticStepsOnlyRestartCaptureToGoDown(t *testing.T) {
	capturer := &restartOnlyCapturer{}
	f := newLocalShare(t, capturer)
	t0 := time.Now()
	at := func(d time.Duration) time.Time { return t0.Add(d) }
	expectStarts := func(want int, why string) {
		t.Helper()
		if got := capturer.startCount(); got != want {
			t.Fatalf("%s: capture started %d times, want %d", why, got, want)
		}
	}

	f.setPath(rtc.QualityStats{RTTMillis: 10})
	f.step(at(0))
	expectStarts(1, "a good path")

	// A short bad spell, as when a path starts relayed and turns direct,
	// does not restart capture.
	f.setPath(rtc.QualityStats{RTTMillis: 300, PacketLossRatio: 0.1})
	f.step(at(time.Minute))
	f.step(at(time.Minute + localShareStepDownHold - time.Second))
	f.setPath(rtc.QualityStats{RTTMillis: 10})
	f.step(at(time.Minute + localShareStepDownHold))
	expectStarts(1, "a bad spell shorter than the hold")

	// A path that stays slow does, once, on the lower rung.
	f.setPath(rtc.QualityStats{RTTMillis: 300, PacketLossRatio: 0.1})
	f.step(at(2 * time.Minute))
	f.step(at(2*time.Minute + localShareStepDownHold))
	expectStarts(2, "a path that stays slow")
	opts, _ := capturer.lastStart()
	if opts.BitrateKbps >= rtc.Profile1080p30.BitrateKbps || opts.OnVideoFrame == nil || opts.DisplayID != "display-0" {
		t.Fatalf("the restart must lower the rate on the share's own callbacks: %+v", opts)
	}
	status := f.s.buildLocalShareStatus(context.Background())
	if status.BitrateKbps != opts.BitrateKbps || status.QualityAdaptive == nil || *status.QualityAdaptive {
		t.Fatalf("status must report the lower rung and that capture is not tuned live: %+v", status)
	}
	lowered := opts.BitrateKbps

	// Recovery never restarts capture to go back up.
	f.setPath(rtc.QualityStats{RTTMillis: 10})
	for i := 1; i <= 10; i++ {
		f.step(at(2*time.Minute + time.Duration(i)*time.Minute))
	}
	expectStarts(2, "a recovered path")
	if status := f.s.buildLocalShareStatus(context.Background()); status.BitrateKbps != lowered {
		t.Fatalf("an automatic step went back up: %+v", status)
	}

	// The sharer's preset still raises it, and starts the restart interval.
	if code, _, _ := f.choose(t, `{"quality":"high"}`); code != http.StatusOK {
		t.Fatalf("preset: code=%d", code)
	}
	expectStarts(3, "a preset")
	chosen := time.Now()
	f.setPath(rtc.QualityStats{RTTMillis: 40, RelayedViaDERP: true})
	f.step(chosen)
	f.step(chosen.Add(localShareStepDownHold))
	expectStarts(3, "a step down within the restart interval")
	f.step(chosen.Add(localShareStepDownInterval))
	expectStarts(4, "a step down after the restart interval")
	if opts, _ := capturer.lastStart(); opts.BitrateKbps != rtc.Profile1080p30.BitrateKbps {
		t.Fatalf("a relayed path must bring the preset down to 1080p30: %+v", opts)
	}
}

// A portal capture may ask the sharer to pick the screen again on a restart,
// so an automatic step never restarts it.
func TestAutomaticStepDownLeavesPortalCaptureAlone(t *testing.T) {
	capturer := &restartOnlyCapturer{displayServer: "wayland"}
	f := newLocalShare(t, capturer)
	t0 := time.Now()
	f.setPath(rtc.QualityStats{RTTMillis: 300, PacketLossRatio: 0.1})
	for i := 0; i < 5; i++ {
		f.step(t0.Add(time.Duration(i) * localShareStepDownInterval))
	}
	if capturer.startCount() != 1 {
		t.Fatalf("a portal capture was restarted %d times", capturer.startCount()-1)
	}
	if status := f.s.buildLocalShareStatus(context.Background()); status.QualityError != "" {
		t.Fatalf("a skipped step down is not an error: %q", status.QualityError)
	}
}

// A refused restart falls back to the settings that were running, the choice
// is refused with an error, and the reported preset stays the previous one.
func TestRefusedPresetRollsBackAndReportsFailure(t *testing.T) {
	capturer := &restartOnlyCapturer{failBitrate: rtc.Profile4K60.BitrateKbps}
	f := newLocalShare(t, capturer)
	f.setPath(rtc.QualityStats{RTTMillis: 10})

	code, _, failure := f.choose(t, `{"quality":"high"}`)
	if code != http.StatusConflict || failure.Code != "quality_not_applied" {
		t.Fatalf("a refused preset must fail explicitly: %d %+v", code, failure)
	}
	opts, _ := capturer.lastStart()
	if !capturer.IsRunning() || opts.TargetFPS != 30 || opts.BitrateKbps != 6000 || opts.OnVideoFrame == nil {
		t.Fatalf("capture must be back on the previous settings: running=%v %+v", capturer.IsRunning(), opts)
	}
	status := f.s.buildLocalShareStatus(context.Background())
	if !status.Active || status.QualityOverride != "auto" || status.QualityProfile != rtc.Profile1080p30.Name || status.QualityError == "" {
		t.Fatalf("status after a refused preset: %+v", status)
	}
	// The failure does not turn into a retry loop.
	starts := capturer.startCount()
	f.step(time.Now().Add(time.Minute))
	if capturer.startCount() != starts {
		t.Fatal("a refused preset was retried automatically")
	}
}

// If capture cannot be brought back at all the share is over, and says so.
func TestFailedRollbackStopsTheShare(t *testing.T) {
	capturer := &restartOnlyCapturer{}
	f := newLocalShare(t, capturer)
	f.setPath(rtc.QualityStats{RTTMillis: 10})
	capturer.failAll = true

	code, _, failure := f.choose(t, `{"quality":"high"}`)
	if code != http.StatusInternalServerError || failure.Code != "capture_restart_failed" {
		t.Fatalf("dead capture: %d %+v", code, failure)
	}
	if f.s.currentLocalShare(f.pub) || f.pub.ctx.Err() == nil || f.s.localShareCount.Load() != 0 {
		t.Fatal("a share without capture must be stopped and released")
	}
	if status := f.s.buildLocalShareStatus(context.Background()); status.Active {
		t.Fatalf("stopped share still reported active: %+v", status)
	}
}

// Before the connection is measured a restart could pin a rate the path does
// not carry. The choice is kept, reported as pending, and applied by exactly
// one restart on the rung the measured path allows.
func TestPresetBeforeThePathIsKnownIsAppliedOnce(t *testing.T) {
	capturer := &restartOnlyCapturer{}
	f := newLocalShare(t, capturer)

	code, status, _ := f.choose(t, `{"quality":"ultra"}`)
	if code != http.StatusOK || !status.QualityPending || status.QualityOverride != "ultra" ||
		status.QualityProfile != rtc.Profile1080p30.Name || !status.QualityBounded {
		t.Fatalf("pending preset: %d %+v", code, status)
	}
	if capturer.startCount() != 1 {
		t.Fatal("capture restarted before the path was known")
	}
	// Still no path: nothing happens.
	f.step(time.Now())
	if capturer.startCount() != 1 {
		t.Fatal("capture restarted without a path")
	}

	// The viewers measure room for 60 fps but not for ultra's bitrate: the
	// one restart goes to the rung the path carries.
	f.pub.quality.noteAvailableBitrate(12e6, time.Now())
	f.setPath(rtc.QualityStats{RTTMillis: 10})
	f.step(time.Now().Add(time.Second))
	opts, _ := capturer.lastStart()
	if capturer.startCount() != 2 || opts.TargetFPS != 60 || opts.BitrateKbps != rtc.Profile4K60.BitrateKbps || opts.OnVideoFrame == nil {
		t.Fatalf("pending preset must restart once on the bounded rung: starts=%d %+v", capturer.startCount(), opts)
	}
	status = f.s.buildLocalShareStatus(context.Background())
	if status.QualityPending || !status.QualityBounded || status.QualityProfile != rtc.Profile4K60.Name {
		t.Fatalf("status after the deferred restart: %+v", status)
	}
	// The path clears up. The preset is now above the encoder, and an
	// automatic step still does not restart capture.
	f.setPath(rtc.QualityStats{RTTMillis: 10})
	f.step(time.Now().Add(5 * time.Minute))
	f.step(time.Now().Add(10 * time.Minute))
	if capturer.startCount() != 2 {
		t.Fatalf("automatic upgrade restarted capture: starts=%d", capturer.startCount())
	}

	// When the measured path only carries what already runs, the pending
	// preset costs no restart at all.
	relayed := &restartOnlyCapturer{}
	g := newLocalShare(t, relayed)
	if code, _, _ := g.choose(t, `{"quality":"ultra"}`); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	g.setPath(rtc.QualityStats{RTTMillis: 40, RelayedViaDERP: true})
	g.step(time.Now().Add(time.Second))
	status = g.s.buildLocalShareStatus(context.Background())
	if relayed.startCount() != 1 || status.QualityPending || !status.QualityBounded || status.QualityProfile != rtc.Profile1080p30.Name {
		t.Fatalf("relay-bounded preset: starts=%d %+v", relayed.startCount(), status)
	}
}

// A window that does not own the share cannot change it, and an unknown
// preset is an error rather than a silent no-op.
func TestQualityRequestRespectsOwnerAndValidatesPreset(t *testing.T) {
	capturer := &restartOnlyCapturer{}
	f := newLocalShare(t, capturer)
	f.setPath(rtc.QualityStats{RTTMillis: 10})

	if code, _, failure := f.choose(t, `{"room_id":"other","participant_id":"me","quality":"high"}`); code != http.StatusConflict || failure.Code != "share_inactive" {
		t.Fatalf("another window changed the share: %d %+v", code, failure)
	}
	if code, _, failure := f.choose(t, `{"quality":"cinematic"}`); code != http.StatusBadRequest || failure.Code != "invalid_quality" {
		t.Fatalf("unknown preset: %d %+v", code, failure)
	}
	if capturer.startCount() != 1 || f.pub.quality.overrideName() != "auto" {
		t.Fatal("a refused request changed the share")
	}
	// After the share stopped there is nothing to change.
	f.s.localShareOpMu.Lock()
	f.s.stopLocalScreenPublisher()
	f.s.localShareOpMu.Unlock()
	if code, _, _ := f.choose(t, `{"quality":"high"}`); code != http.StatusConflict || capturer.IsRunning() {
		t.Fatalf("a stopped share was restarted: code=%d running=%v", code, capturer.IsRunning())
	}
}

// A stop that lands while capture restarts (shutdown and display recovery do
// not wait for the share lock) must not leave capture running.
func TestStopDuringRestartLeavesNoCapture(t *testing.T) {
	capturer := &restartOnlyCapturer{}
	f := newLocalShare(t, capturer)
	f.setPath(rtc.QualityStats{RTTMillis: 10})
	capturer.onStart = func() {
		capturer.onStart = nil
		f.s.stopLocalScreenPublisher()
	}
	code, _, failure := f.choose(t, `{"quality":"high"}`)
	if code != http.StatusConflict || failure.Code != "share_inactive" {
		t.Fatalf("stop during restart: %d %+v", code, failure)
	}
	if capturer.IsRunning() || f.s.localShareCount.Load() != 0 {
		t.Fatal("capture kept running after the share was stopped")
	}
}

// A backend that tunes in place is never restarted, by a preset or otherwise.
func TestPresetTunesALiveBackendInPlace(t *testing.T) {
	capturer := &fakeLiveTunerCapturer{}
	f := newLocalShare(t, capturer)
	f.setPath(rtc.QualityStats{RTTMillis: 10})

	code, status, _ := f.choose(t, `{"quality":"ultra"}`)
	if code != http.StatusOK || len(capturer.starts) != 1 {
		t.Fatalf("live backend restarted: code=%d starts=%d", code, len(capturer.starts))
	}
	if len(capturer.tuned) != 1 || capturer.tuned[0] != [2]int{120, rtc.ProfileUltra120.BitrateKbps} {
		t.Fatalf("tune calls: %+v", capturer.tuned)
	}
	if status.QualityProfile != rtc.ProfileUltra120.Name || status.TargetFPS != 120 ||
		status.QualityAdaptive == nil || !*status.QualityAdaptive || status.QualityBounded {
		t.Fatalf("status: %+v", status)
	}
	// The ladder leaves the starting rung on its own, too.
	g := newLocalShare(t, &fakeLiveTunerCapturer{})
	g.setPath(rtc.QualityStats{RTTMillis: 10})
	g.step(time.Now())
	if status := g.s.buildLocalShareStatus(context.Background()); status.QualityProfile != rtc.ProfileUltra120.Name || status.TargetFPS != 120 {
		t.Fatalf("automatic ladder on a live backend: %+v", status)
	}
}
