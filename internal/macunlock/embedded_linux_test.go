package macunlock

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const testDashboard = "http://127.0.0.1:7443"

func testSession(t *testing.T, timeout time.Duration) (*embeddedSession, net.Conn) {
	t.Helper()
	left, right := net.Pipe()
	t.Cleanup(func() { left.Close(); right.Close() })
	if err := right.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	session, err := serveEmbedded(left, testDashboard, []byte("__DASHBOARD_ORIGIN__"), []byte("app"), timeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Stop(); waitClosed(t, session) })
	return session, right
}

func waitClosed(t *testing.T, s *embeddedSession) {
	t.Helper()
	select {
	case <-s.done:
	case <-time.After(3 * time.Second):
		t.Fatal("session did not shut down")
	}
}

func TestEmbeddedFrameIsolation(t *testing.T) {
	for _, dashboard := range []string{"https://example.org", "http://127.0.0.1.evil", "http://other@localhost:1234", "http://localhost:7443/?x", "http://[::1]/path", "null", ""} {
		if s, err := serveEmbedded(nil, dashboard, nil, nil, time.Second); err != ErrViewer || s != nil {
			t.Fatalf("accepted origin %q", dashboard)
		}
	}
	s, _ := testSession(t, 10*time.Second)
	origin, ticket := s.Address()
	if len(ticket) != 43 || !strings.HasPrefix(origin, "http://127.0.0.1:") || origin == testDashboard {
		t.Fatal("bad local session address")
	}
	for _, tc := range []struct {
		path, dest, host string
		want             int
	}{
		{"/", "iframe", "", 200}, {"/", "document", "", 404}, {"/", "iframe", "example.com", 404},
		{"/?host=localhost", "iframe", "", 404}, {"/viewer.js", "script", "", 200},
		{"/api/rooms", "iframe", "", 404}, {"/stream", "", "", 404},
	} {
		r := httptest.NewRequest("GET", tc.path, nil)
		r.Host = strings.TrimPrefix(origin, "http://")
		if tc.host != "" {
			r.Host = tc.host
		}
		r.Header.Set("Sec-Fetch-Dest", tc.dest)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, r)
		if rec.Code != tc.want || rec.Header().Get("Cache-Control") != "no-store" || strings.Contains(rec.Body.String(), ticket) {
			t.Fatalf("unsafe frame response %q: %d", tc.path, rec.Code)
		}
		if tc.path == "/" && tc.want == 200 {
			csp := rec.Header().Get("Content-Security-Policy")
			for _, required := range []string{"default-src 'none'", "form-action 'none'", "frame-ancestors " + testDashboard + ";", "connect-src ws://" + r.Host + "/stream;", "sandbox allow-scripts allow-same-origin"} {
				if !strings.Contains(csp, required) {
					t.Errorf("missing CSP directive %s", required)
				}
			}
			if rec.Body.String() != testDashboard || rec.Header().Get("Referrer-Policy") != "no-referrer" {
				t.Error("unexpected dashboard binding")
			}
		}
	}
}

func dialFrame(t *testing.T, s *embeddedSession, origin, ticket string, allowed bool) net.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	ws, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(s.origin, "http")+"/stream", &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": {origin}}, Subprotocols: []string{"tailassist." + ticket},
	})
	if !allowed {
		if err == nil || resp == nil || resp.StatusCode != http.StatusNotFound {
			t.Fatal("invalid or reused ticket was not rejected")
		}
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.CloseNow() })
	c := websocket.NetConn(t.Context(), ws, websocket.MessageBinary)
	if err := c.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return c
}

func expectData(t *testing.T, r io.Reader, want string) {
	t.Helper()
	got := make([]byte, len(want))
	if _, err := io.ReadFull(r, got); err != nil || string(got) != want {
		t.Fatalf("unexpected fixture response: %v", err)
	}
}

func TestEmbeddedTicketOneUseAndSessionLifecycle(t *testing.T) {
	for _, end := range []string{"frame", "mac", "shutdown"} {
		t.Run(end, func(t *testing.T) {
			s, peer := testSession(t, 10*time.Second)
			origin, ticket := s.Address()
			dialFrame(t, s, testDashboard, ticket, false)
			dialFrame(t, s, origin, strings.Repeat("X", 43), false)
			frame := dialFrame(t, s, origin, ticket, true)
			expectData(t, frame, "RFB 003.008\n")
			dialFrame(t, s, origin, ticket, false)
			// Split reads and writes across WebSocket message boundaries.
			_, _ = io.WriteString(frame, "RFB 003.")
			_, _ = io.WriteString(frame, "008\n")
			expectData(t, frame, "\x01\x1e")
			_, _ = io.WriteString(frame, "\x1e")
			expectData(t, peer, "\x1e")
			if _, err := io.WriteString(peer, "fixture"); err != nil {
				t.Fatal(err)
			}
			expectData(t, frame, "fixture")
			_, _ = io.WriteString(frame, "reply")
			expectData(t, peer, "reply")
			switch end {
			case "frame":
				_ = frame.Close()
			case "mac":
				_ = peer.Close()
			case "shutdown":
				s.Stop()
				s.Stop()
			}
			waitClosed(t, s)
			if end != "mac" {
				if _, err := peer.Read(make([]byte, 1)); err != io.EOF {
					t.Fatalf("peer survived: %v", err)
				}
			}
		})
	}
}

func TestEmbeddedAbandonedFrame(t *testing.T) {
	s, peer := testSession(t, 20*time.Millisecond)
	waitClosed(t, s)
	if _, err := peer.Read(make([]byte, 1)); err != io.EOF {
		t.Fatal("unclaimed approval retained connection")
	}
}

func TestEmbeddedRejectsOtherSecurityMethods(t *testing.T) {
	for _, reply := range []string{"RFB 003.003\n\x1e", "RFB 003.008\n\x02", "RFB 003.008\n\x01", "RFB 003.008\n"} {
		mac := new(bytes.Buffer)
		client := struct {
			io.Reader
			io.Writer
		}{strings.NewReader(reply), io.Discard}
		if selectAccountAuth(client, mac) || mac.Len() != 0 {
			t.Fatal("alternate or partial method forwarded")
		}
	}
}
