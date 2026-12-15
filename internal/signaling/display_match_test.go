package signaling

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/display"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
)

var (
	matchOriginal = display.Mode{Width: 2560, Height: 1440, Scale: 1, RefreshHz: 120}
	matchViewer   = display.Mode{Width: 1920, Height: 1080, Scale: 1, RefreshHz: 120}
	matchOther    = display.Mode{Width: 1280, Height: 720, Scale: 1, RefreshHz: 60}
)

// fakeDisplays is an in-memory display backend with one display that accepts
// only its advertised modes.
type fakeDisplays struct {
	mu       sync.Mutex
	current  display.Mode
	modes    []display.Mode
	setCalls []display.Mode
}

func newFakeDisplays() *fakeDisplays {
	return &fakeDisplays{
		current: matchOriginal,
		modes:   []display.Mode{matchOriginal, matchViewer, {Width: 1920, Height: 1080, Scale: 1, RefreshHz: 60}, matchOther},
	}
}

func (f *fakeDisplays) Status(context.Context) (display.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return display.Status{
		Backend:    "fake",
		CanCreate:  true,
		CanSetMode: true,
		Displays: []display.Display{{
			ID:      "fake-1",
			Name:    "Fake",
			Current: f.current,
			Modes:   append([]display.Mode(nil), f.modes...),
		}},
	}, nil
}

func (f *fakeDisplays) Create(context.Context, display.Mode) (display.Display, error) {
	return display.Display{}, display.ErrUnsupported
}

func (f *fakeDisplays) Remove(context.Context, string) error { return display.ErrUnsupported }

func (f *fakeDisplays) SetMode(_ context.Context, id string, m display.Mode) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id != "fake-1" {
		return display.ErrNotFound
	}
	for _, adv := range f.modes {
		if sameDisplayMode(adv, m) {
			f.current = m
			f.setCalls = append(f.setCalls, m)
			return nil
		}
	}
	return display.ErrNotFound
}

func (f *fakeDisplays) Close() error { return nil }

// setElsewhere simulates a mode change made outside "Match my screen".
func (f *fakeDisplays) setElsewhere(m display.Mode) {
	f.mu.Lock()
	f.current = m
	f.mu.Unlock()
}

func (f *fakeDisplays) snapshot() (display.Mode, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.current, len(f.setCalls)
}

type matchFixture struct {
	srv      *Server
	displays *fakeDisplays
	room     protocol.Room
}

func newMatchFixture(t *testing.T) *matchFixture {
	t.Helper()
	prev := displayMatchRestoreDelay
	displayMatchRestoreDelay = 40 * time.Millisecond
	t.Cleanup(func() { displayMatchRestoreDelay = prev })

	srv := NewServer(ServerConfig{Manager: NewManager(ManagerConfig{HostName: "MatchHost"})})
	t.Cleanup(func() { _ = srv.Close() })
	displays := newFakeDisplays()
	srv.displayManager = displays

	room, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{Title: "Match", Mode: protocol.RoomModePrivateTailnet})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	return &matchFixture{srv: srv, displays: displays, room: room}
}

func (f *matchFixture) join(t *testing.T, name string, control bool) protocol.Participant {
	t.Helper()
	p, err := f.srv.manager.RequestJoin(f.room.ID, protocol.JoinRoomRequest{
		Token:       f.room.Token,
		PIN:         f.room.PIN,
		DisplayName: name,
		Role:        protocol.RolePeer,
	}, name+"@example.com")
	if err != nil {
		t.Fatalf("RequestJoin: %v", err)
	}
	if _, err := f.srv.manager.ApproveParticipant(f.room.ID, protocol.ApproveParticipantRequest{ParticipantID: p.ID, GrantInput: control}); err != nil {
		t.Fatalf("ApproveParticipant: %v", err)
	}
	if control {
		f.srv.inputGuard.Grant(p.ID)
	}
	return p
}

func (f *matchFixture) match(t *testing.T, peerID string) protocol.DisplayMatchResult {
	t.Helper()
	return f.srv.matchHostDisplay(context.Background(), f.room.ID, peerID, protocol.DisplayMatchRequest{
		Width: matchViewer.Width, Height: matchViewer.Height, Scale: matchViewer.Scale,
	})
}

func waitForDisplayMode(t *testing.T, d *fakeDisplays, want display.Mode) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cur, _ := d.snapshot(); sameDisplayMode(cur, want) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	cur, _ := d.snapshot()
	t.Fatalf("display mode = %+v, want %+v", cur, want)
}

func TestMatchHostDisplayAllowedForController(t *testing.T) {
	f := newMatchFixture(t)
	ctrl := f.join(t, "ctrl", true)

	res := f.match(t, ctrl.ID)
	if res.Status != "applied" || !res.Restorable {
		t.Fatalf("controller match: %+v", res)
	}
	cur, calls := f.displays.snapshot()
	if !sameDisplayMode(cur, matchViewer) || calls != 1 {
		t.Fatalf("display = %+v after %d calls, want %+v (keeping the current 120 Hz)", cur, calls, matchViewer)
	}
}

func TestMatchHostDisplayRefusedForViewOnly(t *testing.T) {
	f := newMatchFixture(t)
	viewer := f.join(t, "viewer", false)

	if res := f.match(t, viewer.ID); res.Status != "refused" {
		t.Fatalf("view-only match: %+v", res)
	}
	if res := f.srv.restoreHostDisplayForRoom(context.Background(), f.room.ID, viewer.ID); res.Status != "refused" {
		t.Fatalf("view-only restore: %+v", res)
	}
	// Input granted in the room record but not live in the guard is not control.
	half := f.join(t, "half", false)
	f.srv.inputGuard.Grant(half.ID)
	if res := f.match(t, half.ID); res.Status != "refused" {
		t.Fatalf("guard-only grant: %+v", res)
	}
	if res := f.match(t, hostParticipantID); res.Status != "refused" {
		t.Fatalf("host participant over the control channel: %+v", res)
	}
	if _, calls := f.displays.snapshot(); calls != 0 {
		t.Fatalf("display changed %d times for refused requests", calls)
	}
}

func TestMatchHostDisplayReportsMissingExactMode(t *testing.T) {
	f := newMatchFixture(t)
	ctrl := f.join(t, "ctrl", true)
	res := f.srv.matchHostDisplay(context.Background(), f.room.ID, ctrl.ID, protocol.DisplayMatchRequest{Width: 1366, Height: 768, Scale: 1})
	if res.Status != "no_exact_mode" || !res.CanCreateVirtual {
		t.Fatalf("got %+v", res)
	}
	if _, calls := f.displays.snapshot(); calls != 0 {
		t.Fatal("a missing mode must not be approximated")
	}
}

func TestMatchHostDisplayRestoresAfterLastViewerLeaves(t *testing.T) {
	f := newMatchFixture(t)
	ctrl := f.join(t, "ctrl", true)
	if res := f.match(t, ctrl.ID); res.Status != "applied" {
		t.Fatalf("match: %+v", res)
	}
	f.srv.removeDepartedParticipant(context.Background(), f.room.ID, ctrl.ID, "left")
	waitForDisplayMode(t, f.displays, matchOriginal)
}

func TestMatchHostDisplayKeepsModeChangedElsewhere(t *testing.T) {
	f := newMatchFixture(t)
	ctrl := f.join(t, "ctrl", true)
	if res := f.match(t, ctrl.ID); res.Status != "applied" {
		t.Fatalf("match: %+v", res)
	}
	f.displays.setElsewhere(matchOther)
	_, before := f.displays.snapshot()

	f.srv.removeDepartedParticipant(context.Background(), f.room.ID, ctrl.ID, "left")
	time.Sleep(4 * displayMatchRestoreDelay)
	cur, after := f.displays.snapshot()
	if !sameDisplayMode(cur, matchOther) || after != before {
		t.Fatalf("restore touched a display changed elsewhere: %+v (%d -> %d calls)", cur, before, after)
	}
}

func TestMatchHostDisplayRestoreCancelledWhenViewerRejoins(t *testing.T) {
	f := newMatchFixture(t)
	ctrl := f.join(t, "ctrl", true)
	if res := f.match(t, ctrl.ID); res.Status != "applied" {
		t.Fatalf("match: %+v", res)
	}
	f.srv.removeDepartedParticipant(context.Background(), f.room.ID, ctrl.ID, "left")
	f.join(t, "ctrl-again", true)

	time.Sleep(4 * displayMatchRestoreDelay)
	if cur, _ := f.displays.snapshot(); !sameDisplayMode(cur, matchViewer) {
		t.Fatalf("restore fired although a viewer rejoined: %+v", cur)
	}
}

func TestMatchHostDisplayNewMatchCancelsPendingRestore(t *testing.T) {
	f := newMatchFixture(t)
	ctrl := f.join(t, "ctrl", true)
	if res := f.match(t, ctrl.ID); res.Status != "applied" {
		t.Fatalf("match: %+v", res)
	}
	// Arm the restore as if the room had emptied, then match again first.
	f.srv.displayMatchMu.Lock()
	rec := f.srv.displayMatches["fake-1"]
	f.srv.displayMatchMu.Unlock()
	if rec == nil {
		t.Fatal("expected a match record")
	}
	f.srv.displayMatchMu.Lock()
	rec.gen++
	gen := rec.gen
	f.srv.displayMatchMu.Unlock()
	if res := f.match(t, ctrl.ID); res.Status != "already_matched" {
		t.Fatalf("second match: %+v", res)
	}
	f.srv.fireDisplayMatchRestore("fake-1", gen)
	if cur, _ := f.displays.snapshot(); !sameDisplayMode(cur, matchViewer) {
		t.Fatalf("stale restore fired after a new match: %+v", cur)
	}
}

func TestMatchHostDisplayManualRestore(t *testing.T) {
	f := newMatchFixture(t)
	ctrl := f.join(t, "ctrl", true)
	if res := f.match(t, ctrl.ID); res.Status != "applied" {
		t.Fatalf("match: %+v", res)
	}
	res := f.srv.restoreHostDisplayForRoom(context.Background(), f.room.ID, ctrl.ID)
	if res.Status != "restored" {
		t.Fatalf("restore: %+v", res)
	}
	if cur, _ := f.displays.snapshot(); !sameDisplayMode(cur, matchOriginal) {
		t.Fatalf("display = %+v, want %+v", cur, matchOriginal)
	}
}

func TestRoomRefreshCeiling(t *testing.T) {
	srv, _ := newAdaptiveServer(t)
	displays := newFakeDisplays()
	srv.displayManager = displays
	now := time.Now()
	room := "rm_refresh"
	viewers := []rtc.QualityStats{{PeerID: "p_a"}, {PeerID: "p_b"}}

	if got := srv.roomRefreshCeiling(room, viewers, now); got != 60 {
		t.Fatalf("unreported viewers: got %d, want 60", got)
	}
	srv.noteViewerRefresh(room, "p_a", 120)
	if got := srv.roomRefreshCeiling(room, viewers, now); got != 60 {
		t.Fatalf("one unreported viewer: got %d, want 60", got)
	}
	srv.noteViewerRefresh(room, "p_b", 144)
	srv.noteViewerRefresh(room, "p_b", 0)
	srv.noteViewerRefresh(room, "p_b", -120)
	if got := srv.roomRefreshCeiling(room, viewers, now); got != 60 {
		t.Fatalf("invalid reports must be ignored: got %d, want 60", got)
	}
	srv.noteViewerRefresh(room, "p_b", 120)
	if got := srv.roomRefreshCeiling(room, viewers, now); got != 120 {
		t.Fatalf("120 Hz host and viewers: got %d, want 120", got)
	}
	srv.noteViewerRefresh(room, "p_b", 90)
	if got := srv.roomRefreshCeiling(room, viewers, now); got != 90 {
		t.Fatalf("slowest viewer at 90 Hz: got %d, want 90", got)
	}

	// The host display caps the ceiling; the cached value refreshes after a
	// display change.
	srv.noteViewerRefresh(room, "p_b", 120)
	displays.setElsewhere(display.Mode{Width: 2560, Height: 1440, Scale: 1, RefreshHz: 59.94})
	srv.invalidateHostRefresh()
	if got := srv.roomRefreshCeiling(room, viewers, now); got != 60 {
		t.Fatalf("60 Hz host: got %d, want 60", got)
	}
	srv.displayManager = nil
	srv.invalidateHostRefresh()
	if got := srv.roomRefreshCeiling(room, viewers, now); got != 60 {
		t.Fatalf("unknown host refresh: got %d, want 60", got)
	}
}

// liveTuneCapturer records in-place retunes; it must never be restarted for a
// change that a live tuner can apply.
type liveTuneCapturer struct {
	fakeCapturer
	tunes [][2]int
}

func (l *liveTuneCapturer) Tune(fps, kbps int) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.tunes = append(l.tunes, [2]int{fps, kbps})
	return nil
}

func TestLiveTunerAppliesRefreshRungsAndDataSaverWithoutRestart(t *testing.T) {
	capturer := &liveTuneCapturer{}
	srv := NewServer(ServerConfig{
		Version:   "0.1.0-test",
		Manager:   NewManager(ManagerConfig{HostName: "live-host"}),
		Node:      nodeReturning(ownerLogin),
		Capturer:  capturer,
		EnableRTC: true,
	})
	t.Cleanup(func() { _ = srv.Close() })
	if err := srv.startCapture(protocol.StartCaptureRequest{DisplayID: "display-0", TargetFPS: 60, BitrateKbps: 20000}, false); err != nil {
		t.Fatalf("startCapture: %v", err)
	}
	starts := len(capturer.starts)
	now := time.Now()
	srv.tuneNativeCapture(rtc.ProfileUltra120, now, false)
	srv.applyManualQualityOverride("rm_live", "saver", now.Add(time.Second))

	capturer.mu.Lock()
	defer capturer.mu.Unlock()
	if len(capturer.starts) != starts {
		t.Fatalf("capture restarted %d times; live tuning was expected", len(capturer.starts)-starts)
	}
	want := [][2]int{{120, rtc.ProfileUltra120.BitrateKbps}, {30, 3000}}
	if len(capturer.tunes) != len(want) || capturer.tunes[0] != want[0] || capturer.tunes[1] != want[1] {
		t.Fatalf("tunes = %v, want %v", capturer.tunes, want)
	}
}

// secondRoom opens another room on the same host and returns a controller in it.
func (f *matchFixture) secondRoom(t *testing.T, name string) (protocol.Room, protocol.Participant) {
	t.Helper()
	room, err := f.srv.manager.CreateRoom(protocol.CreateRoomRequest{Title: "Second", Mode: protocol.RoomModePrivateTailnet})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	p, err := f.srv.manager.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         room.PIN,
		DisplayName: name,
		Role:        protocol.RolePeer,
	}, name+"@example.com")
	if err != nil {
		t.Fatalf("RequestJoin: %v", err)
	}
	if _, err := f.srv.manager.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{ParticipantID: p.ID, GrantInput: true}); err != nil {
		t.Fatalf("ApproveParticipant: %v", err)
	}
	f.srv.inputGuard.Grant(p.ID)
	return room, p
}

func (f *matchFixture) matchIn(t *testing.T, roomID, peerID string) protocol.DisplayMatchResult {
	t.Helper()
	return f.srv.matchHostDisplay(context.Background(), roomID, peerID, protocol.DisplayMatchRequest{
		Width: matchViewer.Width, Height: matchViewer.Height, Scale: matchViewer.Scale,
	})
}

func assertDisplayStays(t *testing.T, d *fakeDisplays, want display.Mode, why string) {
	t.Helper()
	time.Sleep(4 * displayMatchRestoreDelay)
	if cur, _ := d.snapshot(); !sameDisplayMode(cur, want) {
		t.Fatalf("%s: display mode = %+v, want %+v", why, cur, want)
	}
}

// The engine stopping must not leave the host's monitor in a viewer's mode.
func TestMatchHostDisplayRestoredWhenEngineStops(t *testing.T) {
	f := newMatchFixture(t)
	ctrl := f.join(t, "ctrl", true)
	if res := f.match(t, ctrl.ID); res.Status != "applied" {
		t.Fatalf("match: %+v", res)
	}
	if err := f.srv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if cur, _ := f.displays.snapshot(); !sameDisplayMode(cur, matchOriginal) {
		t.Fatalf("display left at %+v after the engine stopped, want %+v", cur, matchOriginal)
	}
}

// A restore that was still waiting out its delay must run at shutdown.
func TestMatchHostDisplayPendingRestoreRunsWhenEngineStops(t *testing.T) {
	prev := displayMatchRestoreDelay
	f := newMatchFixture(t)
	displayMatchRestoreDelay = time.Hour
	t.Cleanup(func() { displayMatchRestoreDelay = prev })

	ctrl := f.join(t, "ctrl", true)
	if res := f.match(t, ctrl.ID); res.Status != "applied" {
		t.Fatalf("match: %+v", res)
	}
	f.srv.removeDepartedParticipant(context.Background(), f.room.ID, ctrl.ID, "left")
	if cur, _ := f.displays.snapshot(); !sameDisplayMode(cur, matchViewer) {
		t.Fatalf("restore ran before its delay: %+v", cur)
	}
	if err := f.srv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if cur, _ := f.displays.snapshot(); !sameDisplayMode(cur, matchOriginal) {
		t.Fatalf("pending restore lost at shutdown: display at %+v", cur)
	}
}

// Shutdown leaves a mode the user chose by other means alone.
func TestMatchHostDisplayShutdownKeepsModeChangedElsewhere(t *testing.T) {
	f := newMatchFixture(t)
	ctrl := f.join(t, "ctrl", true)
	if res := f.match(t, ctrl.ID); res.Status != "applied" {
		t.Fatalf("match: %+v", res)
	}
	f.displays.setElsewhere(matchOther)
	if err := f.srv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if cur, _ := f.displays.snapshot(); !sameDisplayMode(cur, matchOther) {
		t.Fatalf("shutdown touched a display changed elsewhere: %+v", cur)
	}
}

// A second room asking for the mode already applied must not take the restore
// away from the room that changed the display.
func TestMatchHostDisplaySecondRoomKeepsFirstRoomsRestore(t *testing.T) {
	f := newMatchFixture(t)
	first := f.join(t, "first", true)
	if res := f.match(t, first.ID); res.Status != "applied" {
		t.Fatalf("match: %+v", res)
	}
	roomB, second := f.secondRoom(t, "second")
	if res := f.matchIn(t, roomB.ID, second.ID); res.Status != "already_matched" || !res.Restorable {
		t.Fatalf("second room match: %+v", res)
	}

	// The first room empties: the second still relies on the mode.
	f.srv.removeDepartedParticipant(context.Background(), f.room.ID, first.ID, "left")
	assertDisplayStays(t, f.displays, matchViewer, "second room still has a viewer")

	// The second room empties: nobody is left, so the display goes back.
	f.srv.removeDepartedParticipant(context.Background(), roomB.ID, second.ID, "left")
	waitForDisplayMode(t, f.displays, matchOriginal)
}

// The reverse order: the room that only joined the mode leaves first, and the
// room that changed the display keeps it until its own viewer leaves.
func TestMatchHostDisplaySecondRoomLeavingFirstRestoresNothing(t *testing.T) {
	f := newMatchFixture(t)
	first := f.join(t, "first", true)
	if res := f.match(t, first.ID); res.Status != "applied" {
		t.Fatalf("match: %+v", res)
	}
	roomB, second := f.secondRoom(t, "second")
	if res := f.matchIn(t, roomB.ID, second.ID); res.Status != "already_matched" {
		t.Fatalf("second room match: %+v", res)
	}

	f.srv.removeDepartedParticipant(context.Background(), roomB.ID, second.ID, "left")
	assertDisplayStays(t, f.displays, matchViewer, "first room still has a viewer")

	f.srv.removeDepartedParticipant(context.Background(), f.room.ID, first.ID, "left")
	waitForDisplayMode(t, f.displays, matchOriginal)
}

// Either room that holds the mode may put the display back by hand.
func TestMatchHostDisplayManualRestoreFromEitherRoom(t *testing.T) {
	f := newMatchFixture(t)
	first := f.join(t, "first", true)
	if res := f.match(t, first.ID); res.Status != "applied" {
		t.Fatalf("match: %+v", res)
	}
	roomB, second := f.secondRoom(t, "second")
	if res := f.matchIn(t, roomB.ID, second.ID); res.Status != "already_matched" {
		t.Fatalf("second room match: %+v", res)
	}
	if res := f.srv.restoreHostDisplayForRoom(context.Background(), f.room.ID, first.ID); res.Status != "restored" {
		t.Fatalf("restore from the first room: %+v", res)
	}
	if cur, _ := f.displays.snapshot(); !sameDisplayMode(cur, matchOriginal) {
		t.Fatalf("display at %+v after a manual restore", cur)
	}
}
