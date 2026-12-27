package signaling

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
)

type probeNode struct {
	*tailnet.LocalDevNode
	peers  []tailnet.PeerInfo
	target atomic.Value
	delay  atomic.Int64
	dials  atomic.Int32
}

func (n *probeNode) Peers(context.Context) ([]tailnet.PeerInfo, error) { return n.peers, nil }

func (n *probeNode) Status() tailnet.NodeStatus {
	return tailnet.NodeStatus{Mode: "tailnet", Ready: true, BackendState: "Running", TailnetIPs: []string{"100.64.0.1"}}
}

func (n *probeNode) DialContext(ctx context.Context, network, _ string) (net.Conn, error) {
	n.dials.Add(1)
	if wait := time.Duration(n.delay.Load()); wait > 0 {
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	addr, _ := n.target.Load().(string)
	if addr == "" {
		return nil, &net.OpError{Op: "dial", Err: context.DeadlineExceeded}
	}
	var d net.Dialer
	return d.DialContext(ctx, network, addr)
}

func newProbeFixture(t *testing.T, peers ...tailnet.PeerInfo) (*Server, *probeNode, *httptest.Server) {
	t.Helper()
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/health" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.HealthResponse{
			Status: "ok", Version: "v1.0.0", MachineName: "Studio Mac", InputReady: true,
		})
	}))
	t.Cleanup(remote.Close)
	node := &probeNode{LocalDevNode: tailnet.NewLocalDevNode("probe-host", "127.0.0.1:0"), peers: peers}
	node.target.Store(remote.Listener.Addr().String())
	srv := NewServer(ServerConfig{
		Version: "0.1.0-test",
		Manager: NewManager(ManagerConfig{HostName: "probe-host"}),
		Node:    node,
	})
	t.Cleanup(func() { _ = srv.Close() })
	return srv, node, remote
}

func listProbePeers(t *testing.T, srv *Server, query string) []protocol.TailnetPeer {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.handleTailnetPeers(rec, httptest.NewRequest(http.MethodGet, "/api/tailnet/peers"+query, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/tailnet/peers = %d (%s)", rec.Code, rec.Body.String())
	}
	var resp protocol.TailnetPeersResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode peers: %v", err)
	}
	return resp.Peers
}

func setProbeTimings(t *testing.T, timeout, wait time.Duration) {
	t.Helper()
	prevTimeout, prevWait, prevRetry := peerProbeTimeout, peerProbeListWait, peerProbeRetryMin
	peerProbeTimeout, peerProbeListWait, peerProbeRetryMin = timeout, wait, 10*time.Millisecond
	t.Cleanup(func() {
		peerProbeTimeout, peerProbeListWait, peerProbeRetryMin = prevTimeout, prevWait, prevRetry
	})
}

func waitForProbe(t *testing.T, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("probe result did not arrive")
}

func officePeer() tailnet.PeerInfo {
	return tailnet.PeerInfo{ID: "n1", HostName: "office-pc", TailnetIPs: []string{"100.64.0.9"}, Online: true}
}

func TestPeerListIdentifiesSlowPeerWithoutBlockingTheList(t *testing.T) {
	srv, node, _ := newProbeFixture(t, officePeer())
	setProbeTimings(t, 3*time.Second, 40*time.Millisecond)
	node.delay.Store(int64(250 * time.Millisecond))

	started := time.Now()
	first := listProbePeers(t, srv, "")
	if took := time.Since(started); took > 200*time.Millisecond {
		t.Fatalf("list waited %v for a slow peer", took)
	}
	if len(first) != 1 || first[0].IsTailConnect {
		t.Fatalf("slow peer must be listed but not yet identified: %+v", first)
	}

	waitForProbe(t, func() bool {
		peers := listProbePeers(t, srv, "")
		return peers[0].IsTailConnect && peers[0].MachineName == "Studio Mac" && peers[0].CanRemoteControl
	})
}

func TestPeerListKeepsIdentifiedPeerThroughFailedProbe(t *testing.T) {
	srv, node, _ := newProbeFixture(t, officePeer())
	setProbeTimings(t, 150*time.Millisecond, 400*time.Millisecond)
	prevFresh := peerProbeFresh
	peerProbeFresh = 10 * time.Millisecond
	t.Cleanup(func() { peerProbeFresh = prevFresh })

	if peers := listProbePeers(t, srv, ""); !peers[0].IsTailConnect {
		t.Fatalf("reachable peer not identified: %+v", peers)
	}

	node.target.Store("")
	time.Sleep(20 * time.Millisecond)
	dialsBefore := node.dials.Load()
	peers := listProbePeers(t, srv, "")
	if node.dials.Load() == dialsBefore {
		t.Fatal("stale result was not probed again")
	}
	if !peers[0].IsTailConnect || peers[0].MachineName != "Studio Mac" {
		t.Fatalf("one failed probe dropped a known computer: %+v", peers)
	}
}

func TestPeerListBacksOffUnknownPeersAndRefreshForcesProbe(t *testing.T) {
	srv, node, remote := newProbeFixture(t, officePeer())
	setProbeTimings(t, 150*time.Millisecond, 400*time.Millisecond)
	node.target.Store("")
	peerProbeRetryMin = time.Hour

	if peers := listProbePeers(t, srv, ""); peers[0].IsTailConnect {
		t.Fatalf("unreachable peer identified: %+v", peers)
	}
	dials := node.dials.Load()
	listProbePeers(t, srv, "")
	if node.dials.Load() != dials {
		t.Fatal("failed peer was probed again before its retry delay")
	}

	node.target.Store(remote.Listener.Addr().String())
	if peers := listProbePeers(t, srv, "?refresh=1"); !peers[0].IsTailConnect {
		t.Fatalf("refresh did not probe the peer again: %+v", peers)
	}
}

func TestPeerListProbesPeerThatComesBackOnline(t *testing.T) {
	peer := officePeer()
	peer.Online = false
	srv, node, _ := newProbeFixture(t, peer)
	setProbeTimings(t, 150*time.Millisecond, 400*time.Millisecond)
	peerProbeRetryMin = time.Hour

	if peers := listProbePeers(t, srv, ""); peers[0].IsTailConnect || node.dials.Load() != 0 {
		t.Fatalf("offline peer must not be probed: %+v", peers)
	}
	node.peers[0].Online = true
	if peers := listProbePeers(t, srv, ""); !peers[0].IsTailConnect {
		t.Fatalf("peer that came online was not probed: %+v", peers)
	}
}

func TestProbeRetryDelayGrowsAndIsCapped(t *testing.T) {
	probe := cachedPeerProbe{}
	if got := probe.retryAfter(); got != peerProbeFresh {
		t.Fatalf("confirmed peer retry = %v", got)
	}
	last := time.Duration(0)
	for failures := 1; failures <= 12; failures++ {
		probe.failures = failures
		got := probe.retryAfter()
		if got < last || got > peerProbeRetryMax {
			t.Fatalf("failures=%d retry=%v last=%v", failures, got, last)
		}
		last = got
	}
	if last != peerProbeRetryMax {
		t.Fatalf("retry delay cap = %v", last)
	}
}
