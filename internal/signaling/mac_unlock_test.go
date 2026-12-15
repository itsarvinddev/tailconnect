package signaling

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/macunlock"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

type fakeMacViewer struct {
	launches atomic.Int32
	problem  error
	done     chan struct{}
	once     sync.Once
}

func (f *fakeMacViewer) Status(context.Context) (macunlock.Status, error) {
	return macunlock.Status{ViewerAvailable: true, Devices: []macunlock.Device{{ID: "fixture", Name: "mac", IP: "100.64.6.7"}}}, nil
}
func (f *fakeMacViewer) Launch(_ context.Context, id, origin string) (macunlock.Session, error) {
	f.launches.Add(1)
	if id != "fixture" || origin != "http://localhost" {
		return nil, macunlock.ErrIdentity
	}
	if f.problem != nil {
		return nil, f.problem
	}
	return f, nil
}
func (f *fakeMacViewer) Address() (string, string) {
	return "http://127.0.0.1:35151", "one-time-ticket"
}
func (f *fakeMacViewer) Wait() error { <-f.done; return nil }
func (f *fakeMacViewer) Stop()       { f.once.Do(func() { close(f.done) }) }

const viewerRequest = `{"device_id":"fixture","approve":true}`

func viewerCall(h http.Handler, method, body, origin string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://localhost/api/local/mac-unlock", strings.NewReader(body))
	r.Header.Set("Origin", origin)
	r.Header.Set("Content-Type", "application/json")
	r.RemoteAddr = "127.0.0.1:4567"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}
func callLaunch(s *Server) *httptest.ResponseRecorder {
	return viewerCall(s, "POST", viewerRequest, "http://localhost")
}

func viewerSessionCall(s *Server, method, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://localhost/api/local/mac-unlock/session", strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:4567"
	r.Header.Set("Origin", "http://localhost")
	r.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, r)
	return rec
}

func TestMacUnlockConsentAndIsolation(t *testing.T) {
	f := &fakeMacViewer{done: make(chan struct{})}
	s := newRoutePolicyServer(t, ServerConfig{MacViewer: f})
	r := viewerCall(s, "GET", "", "")
	if r.Code != 200 || r.Header().Get("Cache-Control") != "no-store" || !strings.Contains(r.Body.String(), "fixture") {
		t.Fatal("missing local inventory")
	}
	if r := viewerCall(s.GuestHandler(), "POST", viewerRequest, "http://localhost"); r.Code != 403 {
		t.Fatalf("guest allowed: %d", r.Code)
	}
	for _, origin := range []string{"", "null", "http://elsewhere", "http://localhost:8010"} {
		if r := viewerCall(s, "POST", viewerRequest, origin); r.Code != 403 {
			t.Fatalf("origin %q: %d", origin, r.Code)
		}
	}
	for _, body := range []string{`{}`, `{"device_id":"fixture"}`, `{"device_id":"fixture","approve":false}`, `{"device_id":"fixture","approve":true,"password":"unused"}`, `{"device_id":"fixture","approve":true,"host":"localhost"}`, viewerRequest + "{}", viewerRequest + strings.Repeat(" ", 512)} {
		if r := viewerCall(s, "POST", body, "http://localhost"); r.Code != 400 {
			t.Fatalf("bad input allowed: %d", r.Code)
		}
	}
	if f.launches.Load() != 0 {
		t.Fatal("invalid request launched viewer")
	}
	if r := callLaunch(newRoutePolicyServer(t, ServerConfig{})); r.Code != 403 {
		t.Fatal("headless endpoint allowed")
	}
}

func TestMacUnlockExcludesSharingAndControl(t *testing.T) {
	v := &fakeMacViewer{done: make(chan struct{})}
	c := &fixtureDisplayCapture{recovering: true}
	s := newRoutePolicyServer(t, ServerConfig{MacViewer: v, Capturer: c})
	if r := callLaunch(s); r.Code != 409 {
		t.Fatal("capture recovery allowed viewer")
	}
	c.recovering = false
	room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{Title: "In use"})
	if err != nil {
		t.Fatal(err)
	}
	if r := callLaunch(s); r.Code != 409 {
		t.Fatal("open room allowed viewer")
	}
	if _, err := s.manager.CloseRoom(room.ID); err != nil {
		t.Fatal(err)
	}
	s.inputGuard.Grant("peer")
	if r := callLaunch(s); r.Code != 409 {
		t.Fatal("active controller allowed viewer")
	}
	s.inputGuard.Revoke("peer")
	if v.launches.Load() != 0 {
		t.Fatal("viewer started while sharing")
	}

	if r := callLaunch(s); r.Code != 200 || strings.TrimSpace(r.Body.String()) != `{"launched":true,"viewer_origin":"http://127.0.0.1:35151","ticket":"one-time-ticket"}` {
		t.Fatalf("launch failed: %d %s", r.Code, r.Body)
	}
	if r := callLaunch(s); r.Code != 409 || v.launches.Load() != 1 {
		t.Fatal("overlapping viewer accepted")
	}
	if _, ok := s.beginUpdateShutdown(); ok {
		t.Fatal("update while viewer open")
	}
	if err := s.startCapture(protocol.StartCaptureRequest{}, true); err == nil {
		t.Fatal("captured the viewer")
	}
	if unlock, ok := s.lockDirectCreation(httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil)); ok {
		unlock()
		t.Fatal("admitted room while viewer open")
	}
	s.inputGuard.Grant("peer")
	if err := s.handlePeerInputEvent(t.Context(), "room", "peer", protocol.InputEvent{Kind: protocol.InputMouseMove}); !errors.Is(err, input.ErrPermissionDenied) {
		t.Fatal("allowed input into viewer")
	}
	if r := viewerSessionCall(s, "GET", ""); r.Code != 200 || strings.TrimSpace(r.Body.String()) != `{"active":true}` {
		t.Fatal("missing active viewer status")
	}
	for _, body := range []string{`{}`, `{"disconnect":false}`, `{"disconnect":true,"pid":1}`} {
		if r := viewerSessionCall(s, "POST", body); r.Code != 400 || !s.macViewerBusy() {
			t.Fatal("invalid request controlled viewer")
		}
	}
	for range 2 {
		if r := viewerSessionCall(s, "POST", `{"disconnect":true}`); r.Code != 200 || strings.TrimSpace(r.Body.String()) != `{"active":false}` {
			t.Fatalf("viewer termination: %s", r.Body)
		}
	}
	if s.macViewerBusy() {
		t.Fatal("viewer retained the gate")
	}
	if unlock, ok := s.lockDirectCreation(httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil)); !ok {
		t.Fatal("room still blocked")
	} else {
		unlock()
	}
}

func TestMacUnlockErrorAndShutdown(t *testing.T) {
	f := &fakeMacViewer{done: make(chan struct{}), problem: errors.New("internal address and details")}
	s := newRoutePolicyServer(t, ServerConfig{MacViewer: f})
	r := callLaunch(s)
	if r.Code != 503 || strings.Contains(r.Body.String(), "internal address") || s.macViewerBusy() {
		t.Fatal("launch failure leaked details or left gate held")
	}
	if r := callLaunch(s); r.Code != 409 {
		t.Fatal("launch throttling missing")
	}
	v := &fakeMacViewer{done: make(chan struct{})}
	srv := NewServer(ServerConfig{MacViewer: v})
	if r := callLaunch(srv); r.Code != 200 {
		t.Fatal("launch failed")
	}
	_ = srv.Close()
	select {
	case <-v.done:
	case <-time.After(2 * time.Second):
		t.Fatal("viewer survived shutdown")
	}
}

// Simulate a viewer that finishes starting just as cancellation reaches it.
type slowMacLaunch struct {
	*fakeMacViewer
	starting chan struct{}
}

func (v *slowMacLaunch) Launch(ctx context.Context, _, _ string) (macunlock.Session, error) {
	close(v.starting)
	<-ctx.Done()
	return v, nil
}

func TestMacUnlockCancelDuringLaunch(t *testing.T) {
	for _, action := range []string{"disconnect", "shutdown"} {
		t.Run(action, func(t *testing.T) {
			f := &slowMacLaunch{fakeMacViewer: &fakeMacViewer{done: make(chan struct{})}, starting: make(chan struct{})}
			s := NewServer(ServerConfig{MacViewer: f})
			result := make(chan int, 1)
			go func() { result <- callLaunch(s).Code }()
			select {
			case <-f.starting:
			case <-time.After(2 * time.Second):
				t.Fatal("launch never started")
			}
			if r := viewerSessionCall(s, "GET", ""); r.Code != http.StatusConflict || !s.macViewerBusy() {
				t.Fatal("reported a definite viewer state during startup")
			}
			if action == "disconnect" {
				defer s.Close()
				if r := viewerSessionCall(s, "POST", `{"disconnect":true}`); r.Code != http.StatusOK {
					t.Fatalf("disconnect: %s", r.Body)
				}
			} else if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			select {
			case <-f.done:
			default:
				t.Fatal("returned before the viewer stopped")
			}
			if code := <-result; code == http.StatusOK || s.macViewerBusy() {
				t.Fatal("cancelled launch succeeded or held the gate")
			}
		})
	}
}
