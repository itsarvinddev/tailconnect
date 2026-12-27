package signaling

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
)

var (
	peerProbeTimeout  = 4 * time.Second
	peerProbeFresh    = 20 * time.Second
	peerProbeRetryMin = 3 * time.Second
	peerProbeRetryMax = 60 * time.Second
	peerProbeRemember = 15 * time.Minute
	peerProbeListWait = 700 * time.Millisecond
)

type cachedPeerProbe struct {
	checkedAt        time.Time
	confirmedAt      time.Time
	failures         int
	online           bool
	isTailConnect     bool
	machineName      string
	canRemoteControl bool
	lan              []protocol.LANInterface
}

func (c cachedPeerProbe) retryAfter() time.Duration {
	if c.failures == 0 {
		return peerProbeFresh
	}
	delay := peerProbeRetryMin
	for i := 1; i < c.failures && delay < peerProbeRetryMax; i++ {
		delay *= 2
	}
	return min(delay, peerProbeRetryMax)
}

func (c cachedPeerProbe) due(now time.Time, peerOnline bool) bool {
	if c.checkedAt.IsZero() {
		return true
	}
	if peerOnline && !c.online {
		return true
	}
	return now.Sub(c.checkedAt) >= c.retryAfter()
}

func peerHealthURLs(p tailnet.PeerInfo) []string {
	var urls []string
	for _, ip := range p.TailnetIPs {
		if !strings.Contains(ip, ":") {
			urls = append(urls, "http://"+ip+"/api/health")
			break
		}
	}
	if dns := strings.TrimSuffix(strings.TrimSpace(p.DNSName), "."); dns != "" {
		urls = append(urls, "https://"+dns+"/api/health")
	}
	return urls
}

func (s *Server) fetchPeerHealth(ctx context.Context, p tailnet.PeerInfo) (protocol.HealthResponse, bool) {
	urls := peerHealthURLs(p)
	if len(urls) == 0 || s.node == nil {
		return protocol.HealthResponse{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, peerProbeTimeout)
	defer cancel()

	tr := &http.Transport{DialContext: s.node.DialContext, DisableKeepAlives: true}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	type result struct {
		health protocol.HealthResponse
		ok     bool
	}
	results := make(chan result, len(urls))
	for _, u := range urls {
		go func(target string) {
			var out result
			defer func() { results <- out }()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
			if err != nil {
				return
			}
			resp, err := client.Do(req)
			if err != nil {
				return
			}
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return
			}
			var health protocol.HealthResponse
			if json.Unmarshal(body, &health) == nil && health.Status == "ok" && health.Version != "" {
				out = result{health: health, ok: true}
			}
		}(u)
	}
	for range urls {
		if res := <-results; res.ok {
			return res.health, true
		}
	}
	return protocol.HealthResponse{}, false
}

func (s *Server) runPeerProbe(ctx context.Context, p tailnet.PeerInfo) {
	health, ok := s.fetchPeerHealth(ctx, p)
	now := time.Now()

	s.peerProbeMu.Lock()
	defer s.peerProbeMu.Unlock()
	prev := s.peerProbeCache[p.ID]
	next := prev
	next.checkedAt = now
	next.online = true
	if ok {
		next.confirmedAt = now
		next.failures = 0
		next.isTailConnect = true
		if name := strings.TrimSpace(health.MachineName); name != "" {
			next.machineName = name
		}
		next.canRemoteControl = health.InputReady
		next.lan = health.LAN
	} else {
		next.failures = prev.failures + 1
		if prev.confirmedAt.IsZero() || now.Sub(prev.confirmedAt) > peerProbeRemember {
			next.isTailConnect = false
			next.canRemoteControl = false
		}
	}
	s.peerProbeCache[p.ID] = next
}

func (s *Server) startPeerProbe(p tailnet.PeerInfo, force bool) <-chan struct{} {
	now := time.Now()
	s.peerProbeMu.Lock()
	defer s.peerProbeMu.Unlock()

	if done, running := s.peerProbeInflight[p.ID]; running {
		return done
	}
	cached := s.peerProbeCache[p.ID]
	if !p.Online || s.node == nil {
		cached.online = false
		s.peerProbeCache[p.ID] = cached
		return nil
	}
	if !force && !cached.due(now, p.Online) {
		return nil
	}
	done := make(chan struct{})
	s.peerProbeInflight[p.ID] = done
	go func() {
		defer func() {
			s.peerProbeMu.Lock()
			delete(s.peerProbeInflight, p.ID)
			s.peerProbeMu.Unlock()
			close(done)
		}()
		s.runPeerProbe(context.Background(), p)
	}()
	return done
}

func (s *Server) peerProbeSnapshot(p tailnet.PeerInfo) cachedPeerProbe {
	s.peerProbeMu.Lock()
	cached := s.peerProbeCache[p.ID]
	s.peerProbeMu.Unlock()
	if !cached.isTailConnect && isLikelyTailConnectHostname(p.HostName, p.DNSName) {
		cached.isTailConnect = true
	}
	return cached
}

func (s *Server) probePeerTailConnectHealth(ctx context.Context, p tailnet.PeerInfo) cachedPeerProbe {
	if done := s.startPeerProbe(p, false); done != nil {
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
	return s.peerProbeSnapshot(p)
}

func (s *Server) forgetMissingPeerProbes(peers []tailnet.PeerInfo) {
	known := make(map[string]struct{}, len(peers))
	for _, p := range peers {
		known[p.ID] = struct{}{}
	}
	s.peerProbeMu.Lock()
	for id := range s.peerProbeCache {
		if _, ok := known[id]; !ok {
			delete(s.peerProbeCache, id)
		}
	}
	s.peerProbeMu.Unlock()
}
