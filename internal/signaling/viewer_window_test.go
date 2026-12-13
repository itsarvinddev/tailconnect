package signaling

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type viewerClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *viewerClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *viewerClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func TestViewerTicketSingleUse(t *testing.T) {
	store := newViewerTicketStore(nil)
	ticket, err := store.issue("tailassist-1.tailabc123.ts.net", "Laptop")
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if len(ticket) != 64 {
		t.Fatalf("ticket length = %d, want 64 hex characters", len(ticket))
	}
	target, label, ok := store.consume(ticket)
	if !ok || target != "tailassist-1.tailabc123.ts.net" || label != "Laptop" {
		t.Fatalf("consume = (%q, %q, %v)", target, label, ok)
	}
	if _, _, ok := store.consume(ticket); ok {
		t.Fatal("ticket was accepted twice")
	}
	if _, _, ok := store.consume(""); ok {
		t.Fatal("empty ticket accepted")
	}
}

func TestViewerTicketExpires(t *testing.T) {
	clock := &viewerClock{now: time.Unix(1_700_000_000, 0)}
	store := newViewerTicketStore(clock.Now)
	fresh, _ := store.issue("100.64.1.53", "a")
	stale, _ := store.issue("100.64.1.53", "b")
	clock.Advance(viewerTicketTTL - time.Second)
	if _, _, ok := store.consume(fresh); !ok {
		t.Fatal("ticket rejected before it expired")
	}
	clock.Advance(time.Second)
	if _, _, ok := store.consume(stale); ok {
		t.Fatal("ticket accepted after 60 seconds")
	}
	if n := store.outstanding(); n != 0 {
		t.Fatalf("outstanding = %d after expiry, want 0", n)
	}
}

func TestViewerTicketCapDropsOldest(t *testing.T) {
	store := newViewerTicketStore(nil)
	var tickets []string
	for range viewerTicketMax + 2 {
		ticket, err := store.issue("100.64.1.53", "x")
		if err != nil {
			t.Fatalf("issue: %v", err)
		}
		tickets = append(tickets, ticket)
	}
	if n := store.outstanding(); n != viewerTicketMax {
		t.Fatalf("outstanding = %d, want %d", n, viewerTicketMax)
	}
	for _, dropped := range tickets[:2] {
		if _, _, ok := store.consume(dropped); ok {
			t.Fatal("oldest ticket survived the cap")
		}
	}
	for _, kept := range tickets[2:] {
		if _, _, ok := store.consume(kept); !ok {
			t.Fatal("recent ticket was dropped")
		}
	}
}

type viewerHookCall struct {
	url   string
	title string
}

func newViewerServer(t *testing.T, hook func(context.Context, string, string) error) *Server {
	t.Helper()
	srv := NewServer(ServerConfig{Node: &fakeTailnetProxyNode{}, OpenViewerWindow: hook})
	t.Cleanup(func() { _ = srv.Close() })
	return srv
}

func postLocalJSON(t *testing.T, srv *Server, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7443"+path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:43210"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func decodeViewerWindow(t *testing.T, rec *httptest.ResponseRecorder) viewerWindowResponse {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	var resp viewerWindowResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return resp
}

func TestViewerWindowRefusesNonPeerTargets(t *testing.T) {
	called := false
	srv := newViewerServer(t, func(context.Context, string, string) error {
		called = true
		return nil
	})
	for _, target := range []string{
		"",
		"evil.example.com",
		"100.100.100.100",
		"tailassist-9.tailabc123.ts.net",
		"tailassist-1.tailabc123.ts.net:443",
		"http://tailassist-1.tailabc123.ts.net",
		"127.0.0.1",
	} {
		body, _ := json.Marshal(viewerWindowRequest{Target: target, Label: "x"})
		rec := postLocalJSON(t, srv, "/api/system/viewer-window", string(body))
		assertJSONError(t, "target "+target, rec, http.StatusBadRequest, "invalid_target")
	}
	if called {
		t.Fatal("shell hook ran for a refused target")
	}
	if n := srv.viewerTickets.outstanding(); n != 0 {
		t.Fatalf("refused targets left %d tickets", n)
	}
}

func TestViewerWindowWithoutHookIsUnsupported(t *testing.T) {
	srv := newViewerServer(t, nil)
	rec := postLocalJSON(t, srv, "/api/system/viewer-window", `{"target":"tailassist-1.tailabc123.ts.net","label":"Laptop"}`)
	if resp := decodeViewerWindow(t, rec); resp.Opened || resp.Reason != "unsupported" {
		t.Fatalf("response = %+v, want opened=false reason=unsupported", resp)
	}
	if n := srv.viewerTickets.outstanding(); n != 0 {
		t.Fatalf("no-hook path left %d tickets", n)
	}
}

func TestViewerWindowHookFailureReasons(t *testing.T) {
	for _, tc := range []struct {
		err    error
		reason string
	}{
		{ErrViewerWindowUnsupported, "unsupported"},
		{errors.New("exec failed"), "failed"},
	} {
		srv := newViewerServer(t, func(context.Context, string, string) error { return tc.err })
		rec := postLocalJSON(t, srv, "/api/system/viewer-window", `{"target":"100.64.1.53","label":"Laptop"}`)
		if resp := decodeViewerWindow(t, rec); resp.Opened || resp.Reason != tc.reason {
			t.Fatalf("response = %+v, want reason %q", resp, tc.reason)
		}
		if n := srv.viewerTickets.outstanding(); n != 0 {
			t.Fatalf("failed launch left %d tickets", n)
		}
	}
}

func TestViewerWindowOpensAndTicketExchangesOnce(t *testing.T) {
	var calls []viewerHookCall
	srv := newViewerServer(t, func(_ context.Context, u, title string) error {
		calls = append(calls, viewerHookCall{url: u, title: title})
		return nil
	})
	rec := postLocalJSON(t, srv, "/api/system/viewer-window", `{"target":"TailAssist-1.tailabc123.ts.net.","label":"  Studio\u0007 Mac "}`)
	if resp := decodeViewerWindow(t, rec); !resp.Opened || resp.Reason != "" {
		t.Fatalf("response = %+v, want opened", resp)
	}
	if strings.Contains(rec.Body.String(), "viewer=") {
		t.Fatal("response leaked the viewer URL")
	}
	if len(calls) != 1 {
		t.Fatalf("hook calls = %d, want 1", len(calls))
	}
	if calls[0].title != "Studio Mac" {
		t.Fatalf("title = %q", calls[0].title)
	}
	parsed, err := url.Parse(calls[0].url)
	if err != nil || parsed.Scheme != "http" || parsed.Host != "127.0.0.1:7443" || parsed.Path != "/" {
		t.Fatalf("viewer URL = %q (%v)", calls[0].url, err)
	}
	ticket := parsed.Query().Get("viewer")

	exchange := func() *httptest.ResponseRecorder {
		body, _ := json.Marshal(viewerTicketRequest{Ticket: ticket})
		return postLocalJSON(t, srv, "/api/system/viewer-ticket", string(body))
	}
	first := exchange()
	if first.Code != http.StatusOK {
		t.Fatalf("exchange status = %d (body=%s)", first.Code, first.Body.String())
	}
	var resp viewerTicketResponse
	if err := json.Unmarshal(first.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Target != "TailAssist-1.tailabc123.ts.net" || resp.Label != "Studio Mac" {
		t.Fatalf("exchange = %+v", resp)
	}
	assertJSONError(t, "second exchange", exchange(), http.StatusNotFound, "viewer_ticket_not_found")
	assertJSONError(t, "unknown ticket",
		postLocalJSON(t, srv, "/api/system/viewer-ticket", `{"ticket":"`+strings.Repeat("ab", 32)+`"}`),
		http.StatusNotFound, "viewer_ticket_not_found")
}
