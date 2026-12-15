package signaling

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/storage"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
	"github.com/itsarvinddev/tailconnect/internal/wol"
)

// wakeNode overrides identity resolution and peer discovery so the wake routes
// can be exercised without a live tailnet.
type wakeNode struct {
	*tailnet.LocalDevNode
	status   tailnet.NodeStatus
	peers    []tailnet.PeerInfo
	peersErr error
	whoisFn  func(ctx context.Context, addr string) (tailnet.WhoIsIdentity, error)
}

func (n *wakeNode) WhoIs(ctx context.Context, addr string) (tailnet.WhoIsIdentity, error) {
	if n.whoisFn == nil {
		return tailnet.WhoIsIdentity{}, errors.New("whoIs unavailable")
	}
	return n.whoisFn(ctx, addr)
}

func (n *wakeNode) Status() tailnet.NodeStatus { return n.status }

func (n *wakeNode) Peers(context.Context) ([]tailnet.PeerInfo, error) {
	if n.peersErr != nil {
		return nil, n.peersErr
	}
	return n.peers, nil
}

// wakeTestSender returns a Sender whose only permitted destination is a
// loopback listener, so a handler test can prove a real datagram left the
// process without putting a packet on the host's LAN.
func wakeTestSender(t *testing.T) (*wol.Sender, *net.UDPConn) {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	sender := &wol.Sender{
		Port: conn.LocalAddr().(*net.UDPAddr).Port,
		Enumerate: func() ([]wol.Interface, error) {
			return []wol.Interface{{
				Name:      "lo-test",
				IP:        "127.0.0.1",
				Broadcast: "127.0.0.1",
				Subnet:    "127.0.0.0/8",
			}}, nil
		},
		// Rejecting everything but loopback also keeps the limited broadcast
		// from being sprayed onto the real network during a test run.
		Allow: func(ip net.IP, _ []wol.Interface) bool { return ip.IsLoopback() },
	}
	return sender, conn
}

func newWakeServer(t *testing.T, node tailnet.Node, mgr *wol.Manager) (*Server, *storage.MemoryRepository) {
	t.Helper()
	store := storage.NewMemoryRepository()
	srv := NewServer(ServerConfig{
		Version: "0.1.0-test",
		Manager: NewManager(ManagerConfig{HostName: "wake-host"}),
		Node:    node,
		Store:   store,
	})
	if mgr != nil {
		srv.AttachWakeManager(mgr)
	}
	t.Cleanup(func() {
		srv.DetachWakeManager()
		_ = srv.Close()
	})
	return srv, store
}

// wakeMux mirrors the registration the production wiring is expected to add,
// so the tests exercise method routing as well as the handlers.
func wakeMux(srv *Server) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/wake/targets", srv.handleListWakeTargets)
	mux.HandleFunc("POST /api/wake", srv.handleWake)
	mux.HandleFunc("GET /api/lan", srv.handleListLAN)
	return mux
}

func callWakeRoute(t *testing.T, srv *Server, method, path, remote, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	req.RemoteAddr = remote
	rec := httptest.NewRecorder()
	wakeMux(srv).ServeHTTP(rec, req)
	return rec
}

// wakeError decodes the recorder's error body without consuming it, so a test
// can assert on both the code and the message.
func wakeError(t *testing.T, rec *httptest.ResponseRecorder) protocol.ErrorResponse {
	t.Helper()
	var payload protocol.ErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode error body: %v (body %q)", err, rec.Body.String())
	}
	return payload
}

func wakeErrorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	return wakeError(t, rec).Code
}

func decodeWakeResponse(t *testing.T, rec *httptest.ResponseRecorder) wakeResponse {
	t.Helper()
	var out wakeResponse
	if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
		t.Fatalf("decode wake response: %v (body %s)", err, rec.Body.String())
	}
	return out
}

func hasWakeAudit(store *storage.MemoryRepository, action string) bool {
	logs, err := store.RecentAuditLogs(context.Background(), 50)
	if err != nil {
		return false
	}
	for _, entry := range logs {
		if entry.Action == action {
			return true
		}
	}
	return false
}

func loopbackNode() *wakeNode {
	return &wakeNode{
		LocalDevNode: tailnet.NewLocalDevNode("wake-host", "127.0.0.1:7443"),
		status:       tailnet.NodeStatus{Mode: "tailnet", SelfLogin: "owner@example.com", Ready: true},
		whoisFn: func(context.Context, string) (tailnet.WhoIsIdentity, error) {
			return tailnet.WhoIsIdentity{LoginName: "owner@example.com", NodeStableID: "node-1"}, nil
		},
	}
}

func TestHandleWakeSendsLocallyForValidMAC(t *testing.T) {
	sender, conn := wakeTestSender(t)
	mgr := &wol.Manager{Sender: sender, Cache: wol.NewPeerCache()}
	srv, store := newWakeServer(t, loopbackNode(), mgr)

	rec := callWakeRoute(t, srv, http.MethodPost, "/api/wake", "127.0.0.1:51234",
		`{"mac":"aa:bb:cc:dd:ee:ff"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/wake = %d (%s), want 200", rec.Code, rec.Body.String())
	}

	body := decodeWakeResponse(t, rec)
	if !body.OK {
		t.Fatal("ok = false, want true")
	}
	if body.Relayed {
		t.Fatal("relayed = true, want a local send")
	}
	if body.MAC != "aa:bb:cc:dd:ee:ff" {
		t.Fatalf("mac = %q, want aa:bb:cc:dd:ee:ff", body.MAC)
	}
	if !strings.Contains(body.Via, "127.0.0.1") {
		t.Fatalf("via = %q, want it to name the local segment", body.Via)
	}

	if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	buf := make([]byte, 2048)
	n, _, err := conn.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("ReadFromUDP: %v", err)
	}
	if n != 102 {
		t.Fatalf("datagram length = %d, want the 102-byte magic packet", n)
	}

	if !hasWakeAudit(store, "wake.sent") {
		t.Fatal("expected a wake.sent audit entry")
	}
}

func TestHandleWakeRejectsInvalidMAC(t *testing.T) {
	sender, _ := wakeTestSender(t)
	mgr := &wol.Manager{Sender: sender, Cache: wol.NewPeerCache()}
	srv, _ := newWakeServer(t, loopbackNode(), mgr)

	for _, body := range []string{
		`{"mac":"aa:bb:cc:dd:ee"}`,
		`{"mac":"aa-bb-cc-dd-ee-ff"}`,
		`{"mac":"zz:bb:cc:dd:ee:ff"}`,
		`{"mac":"00:00:00:00:00:00"}`,
		`{"mac":"ff:ff:ff:ff:ff:ff"}`,
	} {
		rec := callWakeRoute(t, srv, http.MethodPost, "/api/wake", "127.0.0.1:51234", body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST /api/wake %s = %d, want 400", body, rec.Code)
		}
		if code := wakeErrorCode(t, rec); code != "invalid_mac" {
			t.Fatalf("error code = %q, want invalid_mac", code)
		}
		if msg := wakeError(t, rec).Error; msg != "Invalid MAC address. Expected XX:XX:XX:XX:XX:XX." {
			t.Fatalf("error message = %q", msg)
		}
	}
}

func TestHandleWakeUnknownPeerIsNotFound(t *testing.T) {
	sender, _ := wakeTestSender(t)
	mgr := &wol.Manager{Sender: sender, Cache: wol.NewPeerCache()}
	srv, _ := newWakeServer(t, loopbackNode(), mgr)

	for _, body := range []string{`{"peer":"ghost"}`, `{}`, ``} {
		rec := callWakeRoute(t, srv, http.MethodPost, "/api/wake", "127.0.0.1:51234", body)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("POST /api/wake %q = %d (%s), want 404", body, rec.Code, rec.Body.String())
		}
		if code := wakeErrorCode(t, rec); code != "wake_target_not_found" {
			t.Fatalf("error code = %q, want wake_target_not_found", code)
		}
	}
}

func TestHandleWakeRejectsDisallowedBroadcast(t *testing.T) {
	sender, conn := wakeTestSender(t)
	mgr := &wol.Manager{Sender: sender, Cache: wol.NewPeerCache()}
	srv, _ := newWakeServer(t, loopbackNode(), mgr)

	for _, dest := range []string{"203.0.113.255", "8.8.8.8", "192.168.1.50", "0.0.0.0"} {
		body := `{"mac":"aa:bb:cc:dd:ee:ff","broadcast":"` + dest + `"}`
		rec := callWakeRoute(t, srv, http.MethodPost, "/api/wake", "127.0.0.1:51234", body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST /api/wake broadcast=%s = %d, want 400", dest, rec.Code)
		}
		if code := wakeErrorCode(t, rec); code != "broadcast_not_allowed" {
			t.Fatalf("error code = %q, want broadcast_not_allowed", code)
		}
	}

	// Nothing may have reached the socket.
	if err := conn.SetReadDeadline(time.Now().Add(150 * time.Millisecond)); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	buf := make([]byte, 2048)
	if n, _, err := conn.ReadFromUDP(buf); err == nil {
		t.Fatalf("a rejected broadcast still sent %d bytes", n)
	}
}

func TestHandleWakeRejectsNonHostCaller(t *testing.T) {
	sender, conn := wakeTestSender(t)
	mgr := &wol.Manager{Sender: sender, Cache: wol.NewPeerCache()}

	// A public Funnel guest: WhoIs cannot resolve it, so it must stay locked out.
	guest := &wakeNode{
		LocalDevNode: tailnet.NewLocalDevNode("wake-host", "127.0.0.1:7443"),
		status:       tailnet.NodeStatus{Mode: "tailnet", SelfLogin: "owner@example.com"},
		whoisFn: func(context.Context, string) (tailnet.WhoIsIdentity, error) {
			return tailnet.WhoIsIdentity{}, errors.New("not a tailnet peer")
		},
	}
	srv, store := newWakeServer(t, guest, mgr)

	for _, remote := range []string{"203.0.113.7:44321", "198.51.100.4:44321"} {
		rec := callWakeRoute(t, srv, http.MethodPost, "/api/wake", remote,
			`{"mac":"aa:bb:cc:dd:ee:ff"}`)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("POST /api/wake from %s = %d (%s), want 403", remote, rec.Code, rec.Body.String())
		}
		if code := wakeErrorCode(t, rec); code != "host_only" {
			t.Fatalf("error code = %q, want host_only", code)
		}
	}

	// The read routes leak LAN topology, so they are gated the same way.
	for _, path := range []string{"/api/wake/targets", "/api/lan"} {
		rec := callWakeRoute(t, srv, http.MethodGet, path, "203.0.113.7:44321", "")
		if rec.Code != http.StatusForbidden {
			t.Fatalf("GET %s from a non-host caller = %d, want 403", path, rec.Code)
		}
	}

	if err := conn.SetReadDeadline(time.Now().Add(150 * time.Millisecond)); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	buf := make([]byte, 2048)
	if n, _, err := conn.ReadFromUDP(buf); err == nil {
		t.Fatalf("a rejected caller still triggered %d bytes", n)
	}

	if !hasWakeAudit(store, "wake_denied") {
		t.Fatal("expected a wake_denied audit entry")
	}
}

func TestHandleWakeAllowsOnlyHostIdentityOnTailnetForRelay(t *testing.T) {
	sender, _ := wakeTestSender(t)
	mgr := &wol.Manager{Sender: sender, Cache: wol.NewPeerCache()}

	// Unrelated tailnet login on a shared tailnet must be rejected (403).
	otherPeer := &wakeNode{
		LocalDevNode: tailnet.NewLocalDevNode("wake-host", "127.0.0.1:7443"),
		status:       tailnet.NodeStatus{Mode: "tailnet", SelfLogin: "owner@example.com"},
		whoisFn: func(context.Context, string) (tailnet.WhoIsIdentity, error) {
			return tailnet.WhoIsIdentity{LoginName: "coworker@example.com"}, nil
		},
	}
	otherSrv, _ := newWakeServer(t, otherPeer, mgr)
	otherRec := callWakeRoute(t, otherSrv, http.MethodPost, "/api/wake", "100.64.0.9:44321",
		`{"mac":"aa:bb:cc:dd:ee:ff"}`)
	if otherRec.Code != http.StatusForbidden {
		t.Fatalf("POST /api/wake from unrelated tailnet login = %d (%s), want 403", otherRec.Code, otherRec.Body.String())
	}

	// A relay peer belonging to the host owner's own login is allowed (200).
	ownerPeer := &wakeNode{
		LocalDevNode: tailnet.NewLocalDevNode("wake-host", "127.0.0.1:7443"),
		status:       tailnet.NodeStatus{Mode: "tailnet", SelfLogin: "owner@example.com"},
		whoisFn: func(context.Context, string) (tailnet.WhoIsIdentity, error) {
			return tailnet.WhoIsIdentity{LoginName: "owner@example.com"}, nil
		},
	}
	ownerSrv, _ := newWakeServer(t, ownerPeer, mgr)
	ownerRec := callWakeRoute(t, ownerSrv, http.MethodPost, "/api/wake", "100.64.0.10:44321",
		`{"mac":"aa:bb:cc:dd:ee:ff"}`)
	if ownerRec.Code != http.StatusOK {
		t.Fatalf("POST /api/wake from owner tailnet relay peer = %d (%s), want 200", ownerRec.Code, ownerRec.Body.String())
	}
}

func TestHandleWakeRelaysThroughPeerOnTargetSubnet(t *testing.T) {
	relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/wake" {
			t.Errorf("relay got %s %s, want POST /api/wake", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(relaySrv.Close)

	sender, _ := wakeTestSender(t)
	mgr := &wol.Manager{
		Sender: sender,
		Cache:  wol.NewPeerCache(),
		Relay: &wol.Relay{Peers: func(context.Context) ([]wol.RelayPeer, error) {
			return []wol.RelayPeer{{
				ID:      "p-office",
				Name:    "office",
				URL:     relaySrv.URL,
				Online:  true,
				Subnets: []string{"192.168.1.0/24"},
			}}, nil
		}},
	}
	mgr.Cache.Upsert(wol.PeerInfo{
		ID:        "desk",
		Name:      "Desk PC",
		MAC:       "aa:bb:cc:dd:ee:01",
		Broadcast: "192.168.1.255",
		Subnet:    "192.168.1.0/24",
	})
	srv, _ := newWakeServer(t, loopbackNode(), mgr)

	rec := callWakeRoute(t, srv, http.MethodPost, "/api/wake", "127.0.0.1:51234", `{"peer":"desk"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/wake = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	body := decodeWakeResponse(t, rec)
	if !body.Relayed {
		t.Fatal("relayed = false, want a relay hop")
	}
	if !strings.Contains(body.Via, "office") {
		t.Fatalf("via = %q, want it to describe the relay peer", body.Via)
	}
}

func TestHandleWakeReportsUnreachable(t *testing.T) {
	sender, _ := wakeTestSender(t)
	mgr := &wol.Manager{Sender: sender, Cache: wol.NewPeerCache()}
	mgr.Cache.Upsert(wol.PeerInfo{ID: "desk", MAC: "aa:bb:cc:dd:ee:01", Subnet: "192.168.1.0/24"})
	srv, _ := newWakeServer(t, loopbackNode(), mgr)

	rec := callWakeRoute(t, srv, http.MethodPost, "/api/wake", "127.0.0.1:51234", `{"peer":"desk"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("POST /api/wake = %d (%s), want 409", rec.Code, rec.Body.String())
	}
	if code := wakeErrorCode(t, rec); code != "wake_unreachable" {
		t.Fatalf("error code = %q, want wake_unreachable", code)
	}
	if !strings.Contains(rec.Body.String(), "192.168.1.0/24") {
		t.Fatalf("body %s must name the subnet that was checked", rec.Body.String())
	}
}

func TestHandleWakeWithoutManagerIsUnavailable(t *testing.T) {
	srv, _ := newWakeServer(t, loopbackNode(), nil)
	rec := callWakeRoute(t, srv, http.MethodPost, "/api/wake", "127.0.0.1:51234",
		`{"mac":"aa:bb:cc:dd:ee:ff"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("POST /api/wake = %d, want 503", rec.Code)
	}
	if code := wakeErrorCode(t, rec); code != "wake_unavailable" {
		t.Fatalf("error code = %q, want wake_unavailable", code)
	}
}

func TestHandleWakeRejectsUnknownFields(t *testing.T) {
	sender, _ := wakeTestSender(t)
	mgr := &wol.Manager{Sender: sender, Cache: wol.NewPeerCache()}
	srv, _ := newWakeServer(t, loopbackNode(), mgr)

	rec := callWakeRoute(t, srv, http.MethodPost, "/api/wake", "127.0.0.1:51234",
		`{"mac":"aa:bb:cc:dd:ee:ff","interface":"en0"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/wake with an unknown field = %d, want 400", rec.Code)
	}
	if code := wakeErrorCode(t, rec); code != "invalid_json" {
		t.Fatalf("error code = %q, want invalid_json", code)
	}
}

func TestHandleListWakeTargetsMergesTailnetAndCache(t *testing.T) {
	sender, _ := wakeTestSender(t)
	mgr := &wol.Manager{Sender: sender, Cache: wol.NewPeerCache()}
	mgr.Cache.Upsert(wol.PeerInfo{
		ID:        "node-nas",
		Name:      "NAS",
		DNS:       "nas.tailnet.ts.net",
		MAC:       "aa:bb:cc:dd:ee:ff",
		Broadcast: "192.168.1.255",
		Subnet:    "192.168.1.0/24",
	})
	// No MAC: must never appear, because there is nothing to send.
	mgr.Cache.Upsert(wol.PeerInfo{ID: "node-laptop", Name: "Laptop", DNS: "laptop.tailnet.ts.net"})
	// Cached but absent from the tailnet: an offline device must still be
	// listed, since it is exactly the one an operator wants to wake.
	mgr.Cache.Upsert(wol.PeerInfo{ID: "node-desk", Name: "Desk", MAC: "aa:bb:cc:dd:ee:01", Subnet: "10.0.0.0/24"})

	node := loopbackNode()
	node.peers = []tailnet.PeerInfo{
		{ID: "node-nas", HostName: "nas", DNSName: "nas.tailnet.ts.net", Online: true},
		{ID: "node-laptop", HostName: "laptop", DNSName: "laptop.tailnet.ts.net", Online: true},
		{ID: "node-phone", HostName: "phone", Online: true},
	}
	srv, _ := newWakeServer(t, node, mgr)

	rec := callWakeRoute(t, srv, http.MethodGet, "/api/wake/targets", "127.0.0.1:51234", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/wake/targets = %d (%s), want 200", rec.Code, rec.Body.String())
	}

	var payload wakeTargetsResponse
	if err := json.NewDecoder(rec.Body).Decode(&payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(payload.Targets) != 2 {
		t.Fatalf("targets = %+v, want exactly the two peers with a known MAC", payload.Targets)
	}
	byID := map[string]wakeTarget{}
	for _, target := range payload.Targets {
		byID[target.ID] = target
	}
	nas, ok := byID["node-nas"]
	if !ok {
		t.Fatalf("targets %+v missing node-nas", payload.Targets)
	}
	if !nas.Online || nas.MAC != "aa:bb:cc:dd:ee:ff" || nas.Broadcast != "192.168.1.255" {
		t.Fatalf("node-nas = %+v, want online with the cached MAC and broadcast", nas)
	}
	desk, ok := byID["node-desk"]
	if !ok {
		t.Fatalf("targets %+v missing the offline node-desk entry", payload.Targets)
	}
	if desk.Online {
		t.Fatalf("node-desk = %+v, want online=false", desk)
	}

	if len(payload.LAN) != 1 || payload.LAN[0].Name != "lo-test" {
		t.Fatalf("lan = %+v, want the injected segment", payload.LAN)
	}
}

func TestHandleListWakeTargetsSurvivesTailnetFailure(t *testing.T) {
	sender, _ := wakeTestSender(t)
	mgr := &wol.Manager{Sender: sender, Cache: wol.NewPeerCache()}
	mgr.Cache.Upsert(wol.PeerInfo{ID: "node-nas", Name: "NAS", MAC: "aa:bb:cc:dd:ee:ff"})

	node := loopbackNode()
	node.peersErr = errors.New("tailnet is down")
	srv, _ := newWakeServer(t, node, mgr)

	rec := callWakeRoute(t, srv, http.MethodGet, "/api/wake/targets", "127.0.0.1:51234", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/wake/targets = %d (%s), want 200 even when the tailnet is down", rec.Code, rec.Body.String())
	}
	var payload wakeTargetsResponse
	if err := json.NewDecoder(rec.Body).Decode(&payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(payload.Targets) != 1 {
		t.Fatalf("targets = %+v, want the cached entry", payload.Targets)
	}
}

func TestHandleListWakeTargetsWithoutTailnet(t *testing.T) {
	sender, _ := wakeTestSender(t)
	mgr := &wol.Manager{Sender: sender, Cache: wol.NewPeerCache()}
	srv, _ := newWakeServer(t, nil, mgr)

	rec := callWakeRoute(t, srv, http.MethodGet, "/api/wake/targets", "127.0.0.1:51234", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/wake/targets = %d, want 200", rec.Code)
	}
	var payload wakeTargetsResponse
	if err := json.NewDecoder(rec.Body).Decode(&payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if payload.Targets == nil {
		t.Fatal("targets must serialise as an empty list, not null")
	}
}

func TestHandleListLAN(t *testing.T) {
	sender, _ := wakeTestSender(t)
	mgr := &wol.Manager{Sender: sender, Cache: wol.NewPeerCache()}
	srv, _ := newWakeServer(t, loopbackNode(), mgr)

	rec := callWakeRoute(t, srv, http.MethodGet, "/api/lan", "127.0.0.1:51234", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/lan = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	var payload lanResponse
	if err := json.NewDecoder(rec.Body).Decode(&payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(payload.LAN) != 1 {
		t.Fatalf("lan = %+v, want one segment", payload.LAN)
	}
	if payload.LAN[0].Broadcast != "127.0.0.1" || payload.LAN[0].Subnet != "127.0.0.0/8" {
		t.Fatalf("lan[0] = %+v", payload.LAN[0])
	}
}

func TestMergeWakeTargetsSkipsPeersWithoutMAC(t *testing.T) {
	got := mergeWakeTargets(
		[]tailnet.PeerInfo{{ID: "a", HostName: "a", Online: true}},
		[]wol.PeerInfo{{ID: "a", MAC: "aa:bb:cc:dd:ee:ff"}, {ID: "b", Name: "b"}},
	)
	if len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("mergeWakeTargets = %+v, want only the entry with a MAC", got)
	}
	if !got[0].Online {
		t.Fatal("the tailnet online flag must win over the cache default")
	}
}

func TestWakeManagerAttachment(t *testing.T) {
	srv, _ := newWakeServer(t, loopbackNode(), nil)
	if srv.wakeManager() != nil {
		t.Fatal("a fresh server must have no wake manager")
	}
	mgr := wol.NewManager()
	srv.AttachWakeManager(mgr)
	if srv.wakeManager() != mgr {
		t.Fatal("AttachWakeManager did not bind the manager")
	}
	srv.DetachWakeManager()
	if srv.wakeManager() != nil {
		t.Fatal("DetachWakeManager did not unbind the manager")
	}
}
