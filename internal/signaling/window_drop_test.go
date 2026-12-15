package signaling

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/files"
	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/windowdrop"
)

// dropLog records the order of clipboard writes, injected input and waits.
type dropLog struct {
	mu     sync.Mutex
	steps  []string
	events []protocol.InputEvent
	paths  []string
}

func (l *dropLog) add(step string) {
	l.mu.Lock()
	l.steps = append(l.steps, step)
	l.mu.Unlock()
}

func (l *dropLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.steps)
}

type dropInjector struct{ log *dropLog }

func (dropInjector) BackendName() string { return "fake" }
func (i dropInjector) Inject(_ context.Context, ev protocol.InputEvent) error {
	i.log.mu.Lock()
	i.log.events = append(i.log.events, ev)
	i.log.steps = append(i.log.steps, string(ev.Kind))
	i.log.mu.Unlock()
	return nil
}
func (i dropInjector) ReleaseAll(context.Context) error {
	i.log.add("release_all")
	return nil
}

type dropClipboard struct {
	richClipboardFixture
	log *dropLog
	err error
}

func (c *dropClipboard) WriteFiles(_ context.Context, paths []string) error {
	c.log.mu.Lock()
	defer c.log.mu.Unlock()
	c.log.steps = append(c.log.steps, "clipboard")
	if c.err != nil {
		return c.err
	}
	c.log.paths = slices.Clone(paths)
	return nil
}

type fakeWindowProber struct {
	mu     sync.Mutex
	result windowdrop.Result
	points []windowdrop.Point
}

func (p *fakeWindowProber) Probe(_ context.Context, pt windowdrop.Point) (windowdrop.Result, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.points = append(p.points, pt)
	return p.result, nil
}

type windowDropFixture struct {
	s         *Server
	log       *dropLog
	clip      *dropClipboard
	prober    *fakeWindowProber
	room      protocol.Room
	stage     string
	consoleOK bool
	sharing   bool
}

func newWindowDropFixture(t *testing.T) *windowDropFixture {
	t.Helper()
	m, err := files.NewManager(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	log := &dropLog{}
	s := NewServer(ServerConfig{Files: m, Injector: dropInjector{log}})
	t.Cleanup(func() {
		_ = s.Close()
		_ = m.Close()
	})
	f := &windowDropFixture{
		s: s, log: log, clip: &dropClipboard{log: log},
		prober: &fakeWindowProber{result: windowdrop.Result{Kind: windowdrop.KindApp, Label: "Notes\x07"}},
		stage:  t.TempDir(), consoleOK: true, sharing: true,
	}
	s.clipboardSyncer = f.clip
	m.SetDestinationDirs(files.DestinationDirs{Clipboard: f.stage, Window: f.stage})
	d := &s.windowDrop
	d.limiter = windowdrop.NewRateLimiter(1000, 1000)
	d.prober = f.prober
	d.console = func(context.Context) bool { return f.consoleOK }
	d.sharing = func() bool { return f.sharing }
	d.pasteMod = "meta"
	d.sleep = func(_ context.Context, wait time.Duration) error {
		if wait != windowDropPasteDelay {
			t.Errorf("paste delay = %v", wait)
		}
		log.add("sleep")
		return nil
	}
	f.room, err = s.manager.CreateRoom(protocol.CreateRoomRequest{})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *windowDropFixture) post(t *testing.T, handler http.HandlerFunc, pid, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/?token="+f.room.Token+"&participant_id="+pid, strings.NewReader(body))
	r.SetPathValue("id", f.room.ID)
	w := httptest.NewRecorder()
	handler(w, r)
	return w
}

func (f *windowDropFixture) probe(t *testing.T, pid string) *httptest.ResponseRecorder {
	return f.post(t, f.s.handleRoomWindowProbe, pid, `{"x":0.5,"y":0.25,"display_id":"display-0"}`)
}

// stageWindowFile uploads and delivers one file with the window destination.
func (f *windowDropFixture) stageWindowFile(t *testing.T, sender, name string) files.Transfer {
	t.Helper()
	tr, err := f.s.files.CreateOffer(files.Offer{RoomID: f.room.ID, SenderPeerID: sender, FileName: name, SizeBytes: 3, Destination: files.DestinationWindow})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.files.Approve(tr.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.files.WriteChunk(tr.ID, 0, []byte("abc")); err != nil {
		t.Fatal(err)
	}
	if tr, err = f.s.files.Finalize(tr.ID); err != nil {
		t.Fatal(err)
	}
	tr = f.s.deliverTransfer(t.Context(), tr)
	if tr.DeliveredPath == "" || tr.DeliveryError != "" || !strings.HasPrefix(tr.DeliveredPath, f.stage) {
		t.Fatalf("window file was not staged: %+v", tr)
	}
	return tr
}

func dropBody(x, y float64, ids ...string) string {
	raw, _ := json.Marshal(protocol.WindowDropRequest{TransferIDs: ids, X: x, Y: y, DisplayID: "display-0"})
	return string(raw)
}

func TestWindowProbeAuthorization(t *testing.T) {
	f := newWindowDropFixture(t)
	controller := approvedClipboardPeer(t, f.s, f.room, "Controller", true)
	viewer := approvedClipboardPeer(t, f.s, f.room, "Viewer", false)
	pending, err := f.s.manager.RequestJoin(f.room.ID, protocol.JoinRoomRequest{Token: f.room.Token, PIN: f.room.PIN, DisplayName: "Pending", Role: protocol.RoleGuest}, "")
	if err != nil {
		t.Fatal(err)
	}

	w := f.probe(t, controller.ID)
	var got protocol.WindowProbeResponse
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || got != (protocol.WindowProbeResponse{Kind: "app", Label: "Notes"}) {
		t.Fatalf("controller probe: %d %s", w.Code, w.Body.String())
	}

	refusal := func(name, pid string) {
		t.Helper()
		if w := f.probe(t, pid); w.Code != http.StatusForbidden {
			t.Fatalf("%s: probe returned %d", name, w.Code)
		}
	}
	refusal("without control", viewer.ID)
	refusal("pending", pending.ID)
	refusal("host", hostParticipantID)

	f.consoleOK = false
	refusal("locked or secure console", controller.ID)
	f.consoleOK = true

	f.sharing = false
	refusal("host screen not shared", controller.ID)
	f.sharing = true

	f.s.roomCtrlMu.Lock()
	f.s.getOrCreateRoomCtrlLocked(f.room.ID).activeSharerID = viewer.ID
	f.s.roomCtrlMu.Unlock()
	refusal("another member's screen", controller.ID)
	f.s.roomCtrlMu.Lock()
	f.s.getOrCreateRoomCtrlLocked(f.room.ID).activeSharerID = ""
	f.s.roomCtrlMu.Unlock()

	f.s.inputGuard.Revoke(controller.ID)
	refusal("revoked control", controller.ID)
	f.s.inputGuard.Grant(controller.ID)

	f.s.files.SetDestinationDirs(files.DestinationDirs{Clipboard: f.stage})
	w = f.probe(t, controller.ID)
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || got != (protocol.WindowProbeResponse{Kind: "none"}) {
		t.Fatalf("disabled window zone must probe none: %d %s", w.Code, w.Body.String())
	}
	if f.s.windowDropZoneEnabled() {
		t.Fatal("the window zone must be disabled without its folder")
	}

	if w := f.post(t, f.s.handleRoomWindowProbe, controller.ID, `{"x":1.5,"y":0}`); w.Code != http.StatusBadRequest {
		t.Fatalf("out-of-range probe returned %d", w.Code)
	}
}

func TestWindowProbeRateLimit(t *testing.T) {
	f := newWindowDropFixture(t)
	f.s.windowDrop.limiter = windowdrop.NewRateLimiter(10, 3)
	a := approvedClipboardPeer(t, f.s, f.room, "A", true)
	b := approvedClipboardPeer(t, f.s, f.room, "B", true)
	codes := make([]int, 0, 5)
	for range 5 {
		codes = append(codes, f.probe(t, a.ID).Code)
	}
	if !slices.Equal(codes, []int{200, 200, 200, 429, 429}) {
		t.Fatalf("burst codes = %v", codes)
	}
	if w := f.probe(t, b.ID); w.Code != http.StatusOK {
		t.Fatalf("probe limits must be per participant, got %d", w.Code)
	}
}

func TestWindowDestinationRequiresControlAndZone(t *testing.T) {
	f := newWindowDropFixture(t)
	controller := approvedClipboardPeer(t, f.s, f.room, "Controller", true)
	viewer := approvedClipboardPeer(t, f.s, f.room, "Viewer", false)
	create := func(pid string) int {
		return f.post(t, f.s.handleRoomCreateTransfer, pid, `{"file_name":"a","destination":"window","size_bytes":0}`).Code
	}
	if code := create(controller.ID); code != http.StatusCreated {
		t.Fatalf("controller window offer returned %d", code)
	}
	if code := create(viewer.ID); code != http.StatusForbidden {
		t.Fatalf("window offer without control returned %d", code)
	}
	f.s.files.SetDestinationDirs(files.DestinationDirs{Clipboard: f.stage})
	if code := create(controller.ID); code != http.StatusForbidden {
		t.Fatalf("window offer with the zone disabled returned %d", code)
	}

	r := httptest.NewRequest(http.MethodGet, "/?token="+f.room.Token+"&participant_id="+controller.ID, nil)
	r.SetPathValue("id", f.room.ID)
	w := httptest.NewRecorder()
	f.s.handleRoomTransferDestinations(w, r)
	if strings.Contains(w.Body.String(), "window") {
		t.Fatalf("a disabled window zone was advertised: %s", w.Body.String())
	}
	f.s.files.SetDestinationDirs(files.DestinationDirs{Clipboard: f.stage, Window: f.stage})
	w = httptest.NewRecorder()
	f.s.handleRoomTransferDestinations(w, r)
	var dests protocol.TransferDestinationsResponse
	if json.Unmarshal(w.Body.Bytes(), &dests) != nil || !slices.Equal(dests.Destinations, []string{"clipboard", "window"}) {
		t.Fatalf("destinations = %s", w.Body.String())
	}
}

func TestWindowDropDeliverySequence(t *testing.T) {
	f := newWindowDropFixture(t)
	controller := approvedClipboardPeer(t, f.s, f.room, "Controller", true)
	// The captured display is the right half of a 2000x1000 virtual desktop.
	f.s.guardedInput.SetDisplayMapping(input.DisplayMapping{VirtualW: 2000, VirtualH: 1000, TargetX: 1000, TargetW: 1000, TargetH: 1000})
	a := f.stageWindowFile(t, controller.ID, "a.txt")
	b := f.stageWindowFile(t, controller.ID, "b.txt")
	if steps := f.log.snapshot(); len(steps) != 0 {
		t.Fatalf("staging alone must not touch the clipboard or input: %v", steps)
	}

	w := f.post(t, f.s.handleRoomWindowDrop, controller.ID, dropBody(0.5, 0.25, a.ID, b.ID))
	var resp protocol.WindowDropResponse
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &resp) != nil || resp.Pasted != 2 {
		t.Fatalf("drop: %d %s", w.Code, w.Body.String())
	}
	want := []string{"clipboard", "mouse_move", "mouse_button", "mouse_button", "sleep", "key_down", "key_up"}
	if got := f.log.snapshot(); !slices.Equal(got, want) {
		t.Fatalf("sequence = %v, want %v", got, want)
	}
	if !slices.Equal(f.log.paths, []string{a.DeliveredPath, b.DeliveredPath}) {
		t.Fatal("both files must go on the clipboard together, in drop order")
	}
	ev := f.log.events
	for i, e := range ev[:3] {
		if e.X != 0.75 || e.Y != 0.25 {
			t.Fatalf("pointer event %d at (%v, %v), want the mapped point (0.75, 0.25)", i, e.X, e.Y)
		}
	}
	if ev[1].Button != protocol.MouseLeft || !ev[1].Pressed || ev[2].Button != protocol.MouseLeft || ev[2].Pressed {
		t.Fatal("expected one left click")
	}
	for _, e := range ev[3:] {
		if e.HIDCode != hidKeyV || !slices.Equal(e.Modifiers, []string{"meta"}) {
			t.Fatal("expected the platform paste shortcut")
		}
	}
	if pts := f.prober.points; len(pts) != 1 || pts[0].X != 0.5 || pts[0].VX != 0.75 || pts[0].VY != 0.25 {
		t.Fatalf("drop target must be re-probed at the drop point: %+v", pts)
	}
	for _, p := range f.log.paths {
		if !f.s.isRecentlyDeliveredClipboardPath(p) {
			t.Fatal("pasted files must be excluded from clipboard echo")
		}
	}
}

func TestWindowDropInjectsNothingWhenStagingFails(t *testing.T) {
	f := newWindowDropFixture(t)
	controller := approvedClipboardPeer(t, f.s, f.room, "Controller", true)
	other := approvedClipboardPeer(t, f.s, f.room, "Other", true)
	a := f.stageWindowFile(t, controller.ID, "a.txt")
	theirs := f.stageWindowFile(t, other.ID, "b.txt")
	pending, err := f.s.files.CreateOffer(files.Offer{RoomID: f.room.ID, SenderPeerID: controller.ID, FileName: "c", SizeBytes: 3, Destination: files.DestinationWindow})
	if err != nil {
		t.Fatal(err)
	}
	plain, err := f.s.files.CreateOffer(files.Offer{RoomID: f.room.ID, SenderPeerID: controller.ID, FileName: "d", SizeBytes: 0, Destination: files.DestinationDownloads})
	if err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		body string
		code int
	}{
		"incomplete upload":    {dropBody(0.5, 0.5, a.ID, pending.ID), http.StatusConflict},
		"another sender":       {dropBody(0.5, 0.5, theirs.ID), http.StatusConflict},
		"other destination":    {dropBody(0.5, 0.5, plain.ID), http.StatusConflict},
		"unknown transfer":     {dropBody(0.5, 0.5, "missing"), http.StatusConflict},
		"duplicate transfer":   {dropBody(0.5, 0.5, a.ID, a.ID), http.StatusConflict},
		"no transfers":         {dropBody(0.5, 0.5), http.StatusBadRequest},
		"invalid point":        {dropBody(-0.1, 0.5, a.ID), http.StatusBadRequest},
		"unauthorized drop":    {"", http.StatusForbidden},
		"desktop at the point": {"", http.StatusConflict},
		"clipboard failure":    {"", http.StatusInternalServerError},
	} {
		pid := controller.ID
		switch name {
		case "unauthorized drop":
			f.s.inputGuard.Revoke(controller.ID)
			tc.body = dropBody(0.5, 0.5, a.ID)
		case "desktop at the point":
			f.prober.result = windowdrop.Result{Kind: windowdrop.KindDesktop}
			tc.body = dropBody(0.5, 0.5, a.ID)
		case "clipboard failure":
			f.clip.err = errors.New("pasteboard busy")
			tc.body = dropBody(0.5, 0.5, a.ID)
		}
		w := f.post(t, f.s.handleRoomWindowDrop, pid, tc.body)
		if w.Code != tc.code {
			t.Errorf("%s: status %d, want %d (%s)", name, w.Code, tc.code, w.Body.String())
		}
		if len(f.log.events) != 0 {
			t.Errorf("%s: input was injected", name)
		}
		if name != "clipboard failure" && len(f.log.snapshot()) != 0 {
			t.Errorf("%s: clipboard was written", name)
		}
		f.s.inputGuard.Grant(controller.ID)
		f.prober.result = windowdrop.Result{Kind: windowdrop.KindApp, Label: "Notes"}
		f.clip.err = nil
		f.log.steps = nil
	}

	f.s.files.SetDestinationDirs(files.DestinationDirs{Clipboard: f.stage})
	if w := f.post(t, f.s.handleRoomWindowDrop, controller.ID, dropBody(0.5, 0.5, a.ID)); w.Code != http.StatusForbidden || len(f.log.snapshot()) != 0 {
		t.Fatalf("a disabled window zone must refuse drops: %d", w.Code)
	}
}

func TestWindowDropDoesNotWriteAfterControlLossDuringProbe(t *testing.T) {
	f := newWindowDropFixture(t)
	controller := approvedClipboardPeer(t, f.s, f.room, "Controller", true)
	file := f.stageWindowFile(t, controller.ID, "one.txt")
	f.s.windowDrop.console = func(context.Context) bool {
		if len(f.prober.points) > 0 {
			f.s.inputGuard.Revoke(controller.ID)
		}
		return true
	}
	w := f.post(t, f.s.handleRoomWindowDrop, controller.ID, dropBody(.5, .5, file.ID))
	if w.Code != http.StatusForbidden || len(f.log.snapshot()) != 0 {
		t.Fatal("revoked drop changed the clipboard or injected input")
	}
}

func TestWindowDropStopsWhenControlEndsBeforePaste(t *testing.T) {
	f := newWindowDropFixture(t)
	controller := approvedClipboardPeer(t, f.s, f.room, "Controller", true)
	a := f.stageWindowFile(t, controller.ID, "a.txt")
	f.s.windowDrop.sleep = func(context.Context, time.Duration) error {
		f.s.inputGuard.Revoke(controller.ID)
		return nil
	}
	if w := f.post(t, f.s.handleRoomWindowDrop, controller.ID, dropBody(0.5, 0.5, a.ID)); w.Code != http.StatusForbidden {
		t.Fatalf("revoked drop returned %d", w.Code)
	}
	for _, e := range f.log.events {
		if e.Kind == protocol.InputKeyDown || e.Kind == protocol.InputKeyUp {
			t.Fatal("the paste shortcut was sent after control ended")
		}
	}
}
