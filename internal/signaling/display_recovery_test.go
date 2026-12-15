package signaling

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/display"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

type fixtureScreens struct {
	status           display.Status
	created, removed int
	publish          func()
	captureID        string
}

func (m *fixtureScreens) Status(context.Context) (display.Status, error) { return m.status, nil }
func (m *fixtureScreens) Create(_ context.Context, mode display.Mode) (display.Display, error) {
	m.created++
	m.publish()
	return display.Display{ID: "14", CaptureID: m.captureID, Virtual: true, Current: mode}, nil
}
func (m *fixtureScreens) Remove(_ context.Context, id string) error {
	if id != "14" {
		panic("attempted to remove someone else's output")
	}
	m.removed++
	return nil
}
func (m *fixtureScreens) SetMode(context.Context, string, display.Mode) error {
	panic("unexpected mode change")
}
func (m *fixtureScreens) Close() error { return nil }

type fixtureDisplayCapture struct {
	fakeCapturer
	state         string
	target        string
	recovering    bool
	invalidations int
}

func (c *fixtureDisplayCapture) Capabilities(context.Context) capture.CaptureCapabilities {
	return capture.CaptureCapabilities{MacDisplayState: c.state, CaptureReady: c.state == "ready", DisplayServer: "quartz"}
}
func (c *fixtureDisplayCapture) ListDisplays(context.Context) ([]capture.DisplayInfo, error) {
	if c.state != "ready" {
		return nil, nil
	}
	return []capture.DisplayInfo{{ID: c.target, Width: 1280, Height: 720, Scale: 1, Primary: true}}, nil
}
func (c *fixtureDisplayCapture) ResolveDisplayID(_ context.Context, id string) (string, error) {
	if c.state == "ready" && (id == "display-0" || id == c.target) {
		return c.target, nil
	}
	return "", errors.New("display disappeared")
}
func (c *fixtureDisplayCapture) HasSession() bool        { return c.recovering || c.IsRunning() }
func (c *fixtureDisplayCapture) InvalidateDisplayCache() { c.invalidations++ }
func (c *fixtureDisplayCapture) Stop() error             { c.recovering = false; return c.fakeCapturer.Stop() }

func displayFixtures(t *testing.T) (*Server, *fixtureScreens, *fixtureDisplayCapture) {
	t.Helper()
	c := &fixtureDisplayCapture{state: capture.MacNoDisplay, target: "cg-14-546"}
	m := &fixtureScreens{status: display.Status{Backend: "coregraphics", CanCreate: true}, captureID: c.target, publish: func() { c.state = "ready" }}
	s := &Server{mux: http.NewServeMux(), capturer: c, displayManager: m, activeDisplay: "cg-4-249"}
	show := true
	s.hostCursorOverride = &show
	s.registerDisplayRoutes()
	return s, m, c
}
func recoverRequest(s *Server, body string, owner bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/displays/recover", strings.NewReader(body))
	if owner {
		r.RemoteAddr = "127.0.0.1:8888"
	}
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, r)
	return w
}

const approveDisplay = `{"approve":true}`

func TestDisplayRecoveryAuthorization(t *testing.T) {
	s, m, _ := displayFixtures(t)
	if rec := recoverRequest(s, approveDisplay, false); rec.Code != 403 {
		t.Fatal(rec.Code)
	}
	for _, body := range []string{"", `{}`, `{"approve":false}`, `{"approve":true,"id":"99"}`, approveDisplay + approveDisplay} {
		if rec := recoverRequest(s, body, true); rec.Code != 400 {
			t.Fatalf("%s status %d", body, rec.Code)
		}
	}
	if m.created != 0 {
		t.Fatal("unapproved display created")
	}
}
func TestDisplayRecoveryRequiresPositiveNoDisplay(t *testing.T) {
	for _, state := range []string{"ready", "permission_required", "probe_failed", "session_unavailable", ""} {
		s, m, c := displayFixtures(t)
		c.state = state
		if rec := recoverRequest(s, approveDisplay, true); rec.Code != 409 || m.created != 0 {
			t.Fatalf("%q created a display", state)
		}
	}
	s, m, _ := displayFixtures(t)
	m.status.CanCreate = false
	if rec := recoverRequest(s, approveDisplay, true); rec.Code != 409 || m.created != 0 {
		t.Fatal("unsupported host tried to recover")
	}
}

func TestDisplayRecoveryCannotUseOrdinaryCreate(t *testing.T) {
	for _, state := range []string{capture.MacNoDisplay, "permission_required", "probe_failed", "session_unavailable", "", "ready"} {
		s, m, c := displayFixtures(t)
		c.state = state
		status, err := s.managedDisplayStatus(t.Context(), false)
		if err != nil || status.CanRecover != (state == capture.MacNoDisplay) || status.CanCreate != (state == "ready") {
			t.Fatalf("incorrect creation options for %q: %+v %v", state, status, err)
		}
		r := httptest.NewRequest("POST", "/api/displays/virtual", strings.NewReader(`{"width":1280,"height":720,"scale":1,"refresh_hz":60}`))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, r)
		if state == "ready" {
			if w.Code != http.StatusCreated || m.created != 1 {
				t.Fatal("ordinary desktop extension failed")
			}
		} else if w.Code != http.StatusConflict || m.created != 0 {
			t.Fatalf("ordinary creation bypassed recovery for %q", state)
		}
	}
}

func TestDisplayRecoveryExactOutputAndRollback(t *testing.T) {
	for _, problem := range []string{"wrong_output", "reused_number", "mirrored", "locked", "permission_revoked", "cancelled"} {
		t.Run(problem, func(t *testing.T) {
			s, m, c := displayFixtures(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			m.publish = func() {
				c.state = "ready"
				switch problem {
				case "wrong_output":
					c.target = "cg-141-546"
				case "reused_number":
					c.target = "cg-14-547"
				case "mirrored":
					m.captureID = ""
				case "locked":
					c.state = "session_unavailable"
				case "permission_revoked":
					c.state = "permission_required"
				case "cancelled":
					cancel()
				}
			}
			if _, err := s.provisionMacDisplay(ctx, recoverDisplay); err == nil || m.created != 1 || m.removed != 1 || s.activeDisplay != "cg-4-249" {
				t.Fatal("failed recovery changed selection or leaked display")
			}
		})
	}
}

func TestDisplayRecoveryTimeoutAndContention(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, m, c := displayFixtures(t)
		m.publish = func() {
			if err := s.startCapture(protocol.StartCaptureRequest{}, true); err == nil {
				t.Fatal("capture raced display verification")
			}
			if rec := recoverRequest(s, approveDisplay, true); rec.Code != http.StatusConflict {
				t.Fatal("second request raced display verification")
			}
		}
		start := time.Now()
		if rec := recoverRequest(s, approveDisplay, true); rec.Code != http.StatusConflict {
			t.Fatal(rec.Code)
		}
		if time.Since(start) != 4*time.Second || m.created != 1 || m.removed != 1 || c.IsRunning() {
			t.Fatal("recovery wait was not bounded or did not clean up")
		}
	})
}
func TestDisplayRecoveryNoImplicitShare(t *testing.T) {
	s, m, c := displayFixtures(t)
	c.recovering = true
	if status := s.buildCaptureStatus(t.Context()); status.Streaming || !status.Recovering || status.CaptureReady {
		t.Fatal("misleading disconnected status")
	}
	rec := recoverRequest(s, approveDisplay, true)
	if rec.Code != 201 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var res display.Display
	if json.Unmarshal(rec.Body.Bytes(), &res) != nil || !res.Virtual || res.Current.Width != 1280 || res.Current.Height != 720 {
		t.Fatal("unexpected recovery output")
	}
	if c.invalidations < 2 || c.HasSession() || len(c.starts) != 0 || s.activeDisplay != c.target || m.created != 1 || m.removed != 0 {
		t.Fatal("unexpected side effects or stale display")
	}
	if rec := recoverRequest(s, approveDisplay, true); rec.Code != 409 || m.created != 1 {
		t.Fatal("duplicated recovery display")
	}
	if err := s.startCapture(protocol.StartCaptureRequest{DisplayID: "display-0"}, false); err != nil {
		t.Fatal(err)
	}
	if s.captureReq.DisplayID != c.target || len(c.starts) != 1 || c.starts[0].DisplayID != c.target {
		t.Fatal("did not bind primary to stable display")
	}
	c.target = "cg-14-547"
	if err := s.startCapture(s.captureReq, false); err == nil || len(c.starts) != 1 || !c.IsRunning() {
		t.Fatal("silently retargeted on display removal")
	}
}

func prepareRequest(s *Server, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/api/displays/prepare", strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:8888"
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)
	return w
}

func TestDisplayPreparationRequiresIdleUnlockedConsent(t *testing.T) {
	s, m, c := displayFixtures(t)
	c.state = "ready"
	for _, body := range []string{"", "{}", `{"approve":false}`, `{"approve":true,"mode":"mirror"}`} {
		if rec := prepareRequest(s, body); rec.Code != 400 {
			t.Fatalf("consent %s: %d", body, rec.Code)
		}
	}
	for _, state := range []string{"", "permission_required", "session_unavailable", "probe_failed", capture.MacNoDisplay} {
		c.state = state
		if rec := prepareRequest(s, approveDisplay); rec.Code != 409 {
			t.Fatal(state, rec.Code)
		}
	}
	c.state = "ready"
	c.recovering = true
	if rec := prepareRequest(s, approveDisplay); rec.Code != 409 || !c.HasSession() {
		t.Fatal("replaced a pending share")
	}
	c.recovering = false
	m.status.Displays = []display.Display{{Virtual: true, ID: "99"}}
	if rec := prepareRequest(s, approveDisplay); rec.Code != 409 || m.created != 0 {
		t.Fatal("duplicate or unapproved display")
	}
}

type delayedPublication struct {
	*fixtureDisplayCapture
	polls       int
	revealAfter int
}

func (c *delayedPublication) ListDisplays(ctx context.Context) ([]capture.DisplayInfo, error) {
	c.polls++
	displays := []capture.DisplayInfo{{ID: "cg-4-249", Width: 1728, Height: 1117, Scale: 2, Primary: true}}
	if c.polls > c.revealAfter {
		displays = append(displays, capture.DisplayInfo{ID: c.target, Width: 1280, Height: 720, Scale: 1})
	}
	return displays, nil
}

func TestDisplayPreparationWaitsForExactPanelAndPinsOmittedStarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, m, c := displayFixtures(t)
		c.state = "ready"
		d := &delayedPublication{fixtureDisplayCapture: c, revealAfter: 2}
		s.capturer = d
		before := time.Now()
		rec := prepareRequest(s, approveDisplay)
		if rec.Code != 201 || time.Since(before) != 400*time.Millisecond || s.activeDisplay != m.captureID || c.HasSession() || len(c.starts) != 0 {
			t.Fatalf("preparation %d %s after %s", rec.Code, rec.Body, time.Since(before))
		}
		if status := s.buildLocalShareStatus(t.Context()); status.Active || status.DisplayServer != "quartz" || status.DisplayID != m.captureID {
			t.Fatalf("local selection missing: %+v", status)
		}
		if err := s.startCapture(protocol.StartCaptureRequest{}, false); err != nil || s.captureReq.DisplayID != m.captureID || c.starts[0].DisplayID != m.captureID {
			t.Fatal("start lost verified selection", err)
		}
		if rec := prepareRequest(s, approveDisplay); rec.Code != 409 || m.created != 1 || !c.IsRunning() {
			t.Fatal("replaced an active share")
		}
		_ = c.Stop()
		c.target = "cg-4-249"
		if err := s.startCapture(protocol.StartCaptureRequest{}, false); err == nil || len(c.starts) != 1 {
			t.Fatal("missing selected display started a physical share")
		}
		if err := s.startCapture(protocol.StartCaptureRequest{DisplayID: "cg-4-249"}, false); err != nil {
			t.Fatal("explicit replacement failed", err)
		}
	})
}

func TestDisplayPreparationRollback(t *testing.T) {
	for _, problem := range []string{"timeout", "identity", "mirrored", "locked", "permission", "cancel"} {
		t.Run(problem, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, m, c := displayFixtures(t)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				c.state = "ready"
				m.publish = func() {
					switch problem {
					case "timeout":
						c.target = "cg-4-249"
					case "identity":
						c.target = "cg-14-547"
					case "mirrored":
						m.captureID = ""
					case "locked":
						c.state = "session_unavailable"
					case "permission":
						c.state = "permission_required"
					case "cancel":
						cancel()
					}
				}
				start := time.Now()
				if _, err := s.provisionMacDisplay(ctx, prepareDisplay); err == nil || m.created != 1 || m.removed != 1 || s.activeDisplay != "cg-4-249" || c.HasSession() {
					t.Fatal("leaked output or changed selection")
				}
				if problem == "timeout" && time.Since(start) != 4*time.Second {
					t.Fatal("unbounded publication delay")
				}
			})
		})
	}
}
