package signaling

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
	"github.com/itsarvinddev/tailconnect/internal/telemetry"
)

func newCrashReportServer(t *testing.T, enabled bool) (*Server, *captureReporter) {
	t.Helper()
	rep := &captureReporter{ch: make(chan telemetry.Event, 4)}
	tc, err := telemetry.NewClient(telemetry.ClientConfig{
		StatePath:      filepath.Join(t.TempDir(), "telemetry.json"),
		DefaultEnabled: enabled,
		AppVersion:     "0.1.0-test",
		OS:             "linux",
		Arch:           "amd64",
		Reporter:       rep,
		Getenv:         func(string) string { return "" },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tc.Close() })
	srv := NewServer(ServerConfig{
		Version:   "0.1.0-test",
		Manager:   NewManager(ManagerConfig{HostName: "crash-host"}),
		Node:      tailnet.NewLocalDevNode("crash-host", "127.0.0.1:7443"),
		Telemetry: tc,
	})
	return srv, rep
}

func postCrash(srv *Server, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/telemetry/crash", strings.NewReader(body)))
	return rec
}

func decodeAccepted(t *testing.T, rec *httptest.ResponseRecorder) bool {
	t.Helper()
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (%s)", rec.Code, rec.Body.String())
	}
	var resp protocol.ReportCrashResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatal(err)
	}
	return resp.Accepted
}

func TestReportCrashSanitizesAndForwards(t *testing.T) {
	srv, rep := newCrashReportServer(t, true)
	body := `{"kind":"js_error","error_class":"Weird Name!","frames":["onClick@https://host.tail1234.ts.net/assets/index-B2x9k.js:1:4567","@chunk.js?v=2:9:1"]}`
	if !decodeAccepted(t, postCrash(srv, body)) {
		t.Fatal("crash not accepted")
	}
	select {
	case ev := <-rep.ch:
		if ev.Type != telemetry.EventCrash || ev.Component != telemetry.ComponentWeb || ev.Kind != telemetry.CrashKindJSError {
			t.Fatalf("unexpected event %+v", ev)
		}
		if ev.ErrorClass != "Error" {
			t.Fatalf("error_class = %q, want Error", ev.ErrorClass)
		}
		want := []string{"onClick@index-B2x9k.js:1:4567", "?@chunk.js"}
		if strings.Join(ev.Frames, ",") != strings.Join(want, ",") {
			t.Fatalf("frames = %q, want %q", ev.Frames, want)
		}
		raw, _ := json.Marshal(ev)
		if bytes.Contains(raw, []byte("ts.net")) || bytes.Contains(raw, []byte("https")) {
			t.Fatalf("host leaked into payload: %s", raw)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("crash event not reported")
	}

	if decodeAccepted(t, postCrash(srv, body)) {
		t.Fatal("same fingerprint accepted twice on one day")
	}
}

func TestReportCrashRejectsMalformedAndHonoursOptOut(t *testing.T) {
	srv, _ := newCrashReportServer(t, true)
	bad := []string{
		`not json`,
		`{"kind":"panic","error_class":"TypeError","frames":["a@b.js:1:1"]}`,
		`{"kind":"js_error","error_class":"TypeError","frames":[]}`,
		`{"kind":"js_error","error_class":"TypeError","frames":["a@b.js:1:1"],"message":"secret"}`,
		`{"kind":"js_error","error_class":"TypeError","frames":["` + strings.Repeat("a", 5000) + `"]}`,
	}
	for _, body := range bad {
		if rec := postCrash(srv, body); rec.Code != http.StatusBadRequest {
			t.Errorf("body %.40q: status = %d, want 400", body, rec.Code)
		}
	}

	off, rep := newCrashReportServer(t, false)
	if decodeAccepted(t, postCrash(off, `{"kind":"js_rejection","error_class":"TypeError","frames":["a@b.js:1:1"]}`)) {
		t.Fatal("crash accepted while telemetry disabled")
	}
	select {
	case ev := <-rep.ch:
		t.Fatalf("event sent while disabled: %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestReportCrashIsHostOnly(t *testing.T) {
	srv, _ := newCrashReportServer(t, true)
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7443/api/telemetry/crash", strings.NewReader(`{}`))
	req.RemoteAddr = "198.51.100.42:12345"
	rec := httptest.NewRecorder()
	srv.PeerHandler(srv).ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback crash report status = %d, want 403", rec.Code)
	}
}
