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

	"github.com/itsarvinddev/tailconnect/internal/protocol"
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

func TestViewerWindowOpensHostRoomWithoutLeakingToken(t *testing.T) {
	mgr := NewManager(ManagerConfig{})
	room, err := mgr.CreateRoom(protocol.CreateRoomRequest{Title: "Standup"})
	if err != nil {
		t.Fatalf("create room: %v", err)
	}
	var calls []viewerHookCall
	srv := NewServer(ServerConfig{Node: &fakeTailnetProxyNode{}, Manager: mgr, OpenViewerWindow: func(_ context.Context, u, title string) error {
		calls = append(calls, viewerHookCall{url: u, title: title})
		return nil
	}})
	t.Cleanup(func() { _ = srv.Close() })

	body, _ := json.Marshal(viewerWindowRequest{RoomID: room.ID})
	rec := postLocalJSON(t, srv, "/api/system/viewer-window", string(body))
	if resp := decodeViewerWindow(t, rec); !resp.Opened {
		t.Fatalf("response = %+v, want opened", resp)
	}
	if len(calls) != 1 || calls[0].title != "Standup" {
		t.Fatalf("hook calls = %+v", calls)
	}
	if strings.Contains(calls[0].url, room.Token) || strings.Contains(calls[0].url, room.ID) {
		t.Fatal("viewer URL carries the room id or token")
	}
	parsed, _ := url.Parse(calls[0].url)
	ex, _ := json.Marshal(viewerTicketRequest{Ticket: parsed.Query().Get("viewer")})
	first := postLocalJSON(t, srv, "/api/system/viewer-ticket", string(ex))
	var resp viewerTicketResponse
	if err := json.Unmarshal(first.Body.Bytes(), &resp); err != nil || first.Code != http.StatusOK {
		t.Fatalf("exchange = %d %s", first.Code, first.Body.String())
	}
	if resp.RoomID != room.ID || resp.Target != "" || resp.Label != "Standup" {
		t.Fatalf("exchange = %+v", resp)
	}
	if strings.Contains(first.Body.String(), room.Token) {
		t.Fatal("ticket exchange leaked the room token")
	}
}

func TestViewerWindowRefusesUnknownClosedOrAmbiguousRooms(t *testing.T) {
	mgr := NewManager(ManagerConfig{})
	closed, _ := mgr.CreateRoom(protocol.CreateRoomRequest{Title: "Old"})
	if _, err := mgr.CloseRoom(closed.ID); err != nil {
		t.Fatalf("close: %v", err)
	}
	open, _ := mgr.CreateRoom(protocol.CreateRoomRequest{Title: "Open"})
	called := false
	srv := NewServer(ServerConfig{Node: &fakeTailnetProxyNode{}, Manager: mgr, OpenViewerWindow: func(context.Context, string, string) error {
		called = true
		return nil
	}})
	t.Cleanup(func() { _ = srv.Close() })
	for _, tc := range []struct {
		body string
		code string
	}{
		{`{"room_id":"rm_missing","label":"x"}`, "invalid_room"},
		{`{"room_id":"` + closed.ID + `","label":"x"}`, "invalid_room"},
		{`{"room_id":"` + open.ID + `","target":"100.64.1.53","label":"x"}`, "invalid_target"},
	} {
		assertJSONError(t, tc.body, postLocalJSON(t, srv, "/api/system/viewer-window", tc.body), http.StatusBadRequest, tc.code)
	}
	if called || srv.viewerTickets.outstanding() != 0 {
		t.Fatal("refused room opened a window or left a ticket")
	}
}

// exchangeViewerURL exchanges the ticket in a viewer URL the hook received.
func exchangeViewerURL(t *testing.T, srv *Server, rawURL string) (*httptest.ResponseRecorder, viewerTicketResponse) {
	t.Helper()
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("viewer URL: %v", err)
	}
	ex, _ := json.Marshal(viewerTicketRequest{Ticket: parsed.Query().Get("viewer")})
	rec := postLocalJSON(t, srv, "/api/system/viewer-ticket", string(ex))
	var resp viewerTicketResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
	}
	return rec, resp
}

func TestViewerWindowHandsJoinToWindowOnce(t *testing.T) {
	const (
		pin   = "482913"
		token = "tok_SecretInvite-123"
	)
	for _, tc := range []struct {
		name  string
		join  viewerJoin
		label string
		title string
	}{
		{"pin", viewerJoin{Kind: "target", Target: "studio.tailabc123.ts.net", PIN: pin}, "Studio", "Studio"},
		{"known peer", viewerJoin{Kind: "target", Target: "100.64.1.53"}, "", "100.64.1.53"},
		{"tailcat invite", viewerJoin{Kind: "tailcat", Address: "tc" + strings.Repeat("A1_-", 6), RoomID: "rm_abc", Token: token, PIN: pin, HostLabel: "Ada's Mac"}, "Tailcat", "Tailcat"},
		{"invite link", viewerJoin{Kind: "invite", ProxyPrefix: "/api/remote/https/studio.tailabc123.ts.net", RoomID: "rm_abc", Token: token, DisplayName: "Ada", HostLabel: "studio"}, "studio", "studio"},
		{"title hides secrets", viewerJoin{Kind: "invite", ProxyPrefix: "", RoomID: "rm_abc", Token: token}, "join " + token, "TailConnect"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []viewerHookCall
			srv := newViewerServer(t, func(_ context.Context, u, title string) error {
				calls = append(calls, viewerHookCall{url: u, title: title})
				return nil
			})
			body, _ := json.Marshal(viewerWindowRequest{Join: &tc.join, Label: tc.label})
			rec := postLocalJSON(t, srv, "/api/system/viewer-window", string(body))
			if resp := decodeViewerWindow(t, rec); !resp.Opened {
				t.Fatalf("response = %+v, want opened", resp)
			}
			if strings.Contains(rec.Body.String(), token) || strings.Contains(rec.Body.String(), pin) {
				t.Fatal("open response echoed join secrets")
			}
			if len(calls) != 1 || calls[0].title != tc.title {
				t.Fatalf("hook calls = %+v, want title %q", calls, tc.title)
			}
			for _, secret := range []string{token, pin, tc.join.Target, tc.join.Address, tc.join.RoomID} {
				if secret != "" && strings.Contains(calls[0].url, secret) {
					t.Fatalf("window URL carries join data %q", secret)
				}
			}
			first, resp := exchangeViewerURL(t, srv, calls[0].url)
			if first.Code != http.StatusOK || resp.Join == nil {
				t.Fatalf("exchange = %d %s", first.Code, first.Body.String())
			}
			if *resp.Join != tc.join || resp.Target != "" || resp.RoomID != "" {
				t.Fatalf("join = %+v, want %+v", *resp.Join, tc.join)
			}
			again, _ := exchangeViewerURL(t, srv, calls[0].url)
			assertJSONError(t, "second exchange", again, http.StatusNotFound, "viewer_ticket_not_found")
		})
	}
}

func TestViewerWindowRefusesMalformedJoins(t *testing.T) {
	called := false
	srv := newViewerServer(t, func(context.Context, string, string) error {
		called = true
		return nil
	})
	tcAddr := "tc" + strings.Repeat("x", 24)
	for _, body := range []string{
		`{"join":{"kind":"bogus","target":"host"},"label":"x"}`,
		`{"join":{"kind":"target"},"label":"x"}`,
		`{"join":{"kind":"target","target":"a b"},"label":"x"}`,
		`{"join":{"kind":"target","target":"host","pin":"12345"},"label":"x"}`,
		`{"join":{"kind":"target","target":"host","pin":"12a456"},"label":"x"}`,
		`{"join":{"kind":"target","target":"host","token":"t"},"label":"x"}`,
		`{"join":{"kind":"target","target":"host","host_label":"Mac"},"label":"x"}`,
		`{"join":{"kind":"tailcat","address":"tcshort"},"label":"x"}`,
		`{"join":{"kind":"tailcat","address":"` + tcAddr + `","room_id":"rm_a"},"label":"x"}`,
		`{"join":{"kind":"invite","room_id":"rm_a"},"label":"x"}`,
		`{"join":{"kind":"invite","room_id":"rm a","token":"t"},"label":"x"}`,
		`{"join":{"kind":"invite","room_id":"rm_a","token":"t","proxy_prefix":"/api/rooms"},"label":"x"}`,
		`{"join":{"kind":"invite","room_id":"rm_a","token":"t","proxy_prefix":"/api/remote/https/h/extra"},"label":"x"}`,
		`{"join":{"kind":"invite","room_id":"rm_a","token":"t","proxy_prefix":"/api/remote/ftp/h"},"label":"x"}`,
		`{"join":{"kind":"target","target":"host"},"target":"100.64.1.53","label":"x"}`,
		`{"join":{"kind":"target","target":"host"},"auto_share":true,"label":"x"}`,
		`{"join":{"kind":"target","target":"host","extra":1},"label":"x"}`,
	} {
		rec := postLocalJSON(t, srv, "/api/system/viewer-window", body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400", body, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "12a456") || strings.Contains(rec.Body.String(), "rm a") {
			t.Fatalf("%s: error echoed the request: %s", body, rec.Body.String())
		}
	}
	if called || srv.viewerTickets.outstanding() != 0 {
		t.Fatal("refused join opened a window or left a ticket")
	}
}

func TestViewerWindowRoomAutoShareRidesTicket(t *testing.T) {
	mgr := NewManager(ManagerConfig{})
	room, err := mgr.CreateRoom(protocol.CreateRoomRequest{Title: "Support"})
	if err != nil {
		t.Fatalf("create room: %v", err)
	}
	var urls []string
	srv := NewServer(ServerConfig{Node: &fakeTailnetProxyNode{}, Manager: mgr, OpenViewerWindow: func(_ context.Context, u, _ string) error {
		urls = append(urls, u)
		return nil
	}})
	t.Cleanup(func() { _ = srv.Close() })
	body, _ := json.Marshal(viewerWindowRequest{RoomID: room.ID, AutoShare: true})
	if resp := decodeViewerWindow(t, postLocalJSON(t, srv, "/api/system/viewer-window", string(body))); !resp.Opened {
		t.Fatalf("response = %+v", resp)
	}
	if strings.Contains(urls[0], "share") {
		t.Fatal("auto share leaked into the window URL")
	}
	if _, resp := exchangeViewerURL(t, srv, urls[0]); resp.RoomID != room.ID || !resp.AutoShare {
		t.Fatalf("exchange = %+v, want room with auto share", resp)
	}
}

// A shell that reports failure after its window already took the ticket must
// not make the dashboard join a second time.
func TestViewerWindowLateHookFailureAfterExchangeCountsAsOpened(t *testing.T) {
	var srv *Server
	srv = newViewerServer(t, func(_ context.Context, u, _ string) error {
		if rec, _ := exchangeViewerURL(t, srv, u); rec.Code != http.StatusOK {
			t.Fatalf("window exchange = %d", rec.Code)
		}
		return errors.New("shell timed out")
	})
	body := `{"join":{"kind":"target","target":"studio.tailabc123.ts.net","pin":"482913"},"label":"Studio"}`
	if resp := decodeViewerWindow(t, postLocalJSON(t, srv, "/api/system/viewer-window", body)); !resp.Opened {
		t.Fatalf("response = %+v, want opened (window holds the ticket)", resp)
	}
}
