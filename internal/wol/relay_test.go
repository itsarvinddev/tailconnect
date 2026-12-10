package wol

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type relayRecord struct {
	method  string
	path    string
	ctype   string
	origin  string
	body    relayRequest
	rawBody string
}

type relayCapture struct {
	mu  sync.Mutex
	rec relayRecord
}

func (c *relayCapture) snapshot() relayRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rec
}

func relayServer(t *testing.T, capture *relayCapture, status int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
		var decoded relayRequest
		_ = json.Unmarshal(raw, &decoded)

		capture.mu.Lock()
		capture.rec = relayRecord{
			method:  r.Method,
			path:    r.URL.Path,
			ctype:   r.Header.Get("Content-Type"),
			origin:  r.Header.Get("Origin"),
			body:    decoded,
			rawBody: string(raw),
		}
		capture.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func mustParseMAC(t *testing.T, s string) net.HardwareAddr {
	t.Helper()
	mac, err := ParseMAC(s)
	if err != nil {
		t.Fatalf("ParseMAC(%q): %v", s, err)
	}
	return mac
}

func TestRelayPostsToPeerOnTheTargetSubnet(t *testing.T) {
	capture := &relayCapture{}
	srv := relayServer(t, capture, http.StatusOK)

	relay := &Relay{Peers: func(context.Context) ([]RelayPeer, error) {
		return []RelayPeer{
			// Online but on the wrong LAN: must be skipped.
			{ID: "p-other", Name: "other", URL: "http://198.51.100.9:7443", Online: true, Subnets: []string{"10.9.0.0/24"}},
			// Offline: must be skipped even though it is on the right LAN.
			{ID: "p-offline", Name: "offline", URL: "http://198.51.100.10:7443", Online: false, Subnets: []string{"192.168.1.0/24"}},
			{ID: "p-nas", Name: "nas", URL: srv.URL, Online: true, Subnets: []string{"192.168.1.0/24"}},
		}, nil
	}}

	mac := mustParseMAC(t, "aa:bb:cc:dd:ee:ff")
	via, err := relay.Wake(context.Background(), mac, net.ParseIP("192.168.1.255"), "192.168.1.0/24")
	if err != nil {
		t.Fatalf("Wake: %v", err)
	}
	if !strings.Contains(via, "nas") || !strings.Contains(via, "192.168.1.255") {
		t.Fatalf("via = %q, want it to name the relay peer and the broadcast", via)
	}

	got := capture.snapshot()
	if got.method != http.MethodPost {
		t.Fatalf("method = %q, want POST", got.method)
	}
	if got.path != "/api/wake" {
		t.Fatalf("path = %q, want /api/wake", got.path)
	}
	if got.ctype != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got.ctype)
	}
	if got.origin != srv.URL {
		t.Fatalf("Origin = %q, want %q", got.origin, srv.URL)
	}
	if got.body.MAC != "aa:bb:cc:dd:ee:ff" || got.body.Broadcast != "192.168.1.255" {
		t.Fatalf("body = %+v, want the mac and broadcast", got.body)
	}
}

func TestRelayReportsWhenNoPeerCoversTheSubnet(t *testing.T) {
	relay := &Relay{Peers: func(context.Context) ([]RelayPeer, error) {
		return []RelayPeer{
			{ID: "p1", Name: "one", URL: "http://198.51.100.9:7443", Online: true, Subnets: []string{"10.9.0.0/24"}},
			{ID: "p2", Name: "two", URL: "http://198.51.100.10:7443", Online: false, Subnets: []string{"192.168.1.0/24"}},
		}, nil
	}}

	mac := mustParseMAC(t, "aa:bb:cc:dd:ee:ff")
	_, err := relay.Wake(context.Background(), mac, net.ParseIP("192.168.1.255"), "192.168.1.0/24")
	if !errors.Is(err, ErrUnreachable) {
		t.Fatalf("Wake error = %v, want ErrUnreachable", err)
	}
	if !strings.Contains(err.Error(), "192.168.1.0/24") {
		t.Fatalf("error %q must name the subnet that was checked", err)
	}
}

func TestRelaySurfacesPeerFailure(t *testing.T) {
	capture := &relayCapture{}
	srv := relayServer(t, capture, http.StatusForbidden)

	relay := &Relay{Peers: func(context.Context) ([]RelayPeer, error) {
		return []RelayPeer{{ID: "p1", Name: "one", URL: srv.URL, Online: true, Subnets: []string{"192.168.1.0/24"}}}, nil
	}}

	mac := mustParseMAC(t, "aa:bb:cc:dd:ee:ff")
	_, err := relay.Wake(context.Background(), mac, net.ParseIP("192.168.1.255"), "192.168.1.0/24")
	if !errors.Is(err, ErrUnreachable) {
		t.Fatalf("Wake error = %v, want ErrUnreachable", err)
	}
	if !strings.Contains(err.Error(), "403") {
		t.Fatalf("error %q must surface the peer's status", err)
	}
}

func TestRelayRejectsNonHTTPSchemes(t *testing.T) {
	relay := &Relay{Peers: func(context.Context) ([]RelayPeer, error) {
		return []RelayPeer{{ID: "p1", Name: "one", URL: "file:///etc/passwd", Online: true, Subnets: []string{"192.168.1.0/24"}}}, nil
	}}

	mac := mustParseMAC(t, "aa:bb:cc:dd:ee:ff")
	_, err := relay.Wake(context.Background(), mac, net.ParseIP("192.168.1.255"), "192.168.1.0/24")
	if !errors.Is(err, ErrUnreachable) {
		t.Fatalf("Wake error = %v, want ErrUnreachable", err)
	}
	if !strings.Contains(err.Error(), "http or https") {
		t.Fatalf("error %q must explain the rejected scheme", err)
	}
}

func TestRelayWithoutPeerSourceIsUnreachable(t *testing.T) {
	var relay *Relay
	mac := mustParseMAC(t, "aa:bb:cc:dd:ee:ff")
	if _, err := relay.Wake(context.Background(), mac, net.ParseIP("192.168.1.255"), "192.168.1.0/24"); !errors.Is(err, ErrUnreachable) {
		t.Fatalf("Wake error = %v, want ErrUnreachable", err)
	}

	empty := &Relay{Peers: func(context.Context) ([]RelayPeer, error) { return nil, nil }}
	if _, err := empty.Wake(context.Background(), mac, nil, "192.168.1.0/24"); !errors.Is(err, ErrUnreachable) {
		t.Fatalf("Wake with no broadcast error = %v, want ErrUnreachable", err)
	}
}
