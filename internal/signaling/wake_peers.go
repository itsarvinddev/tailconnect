package signaling

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
	"github.com/itsarvinddev/tailconnect/internal/wol"
)

func localLANInterfaces() []protocol.LANInterface {
	ifaces, err := wol.ListInterfaces()
	if err != nil || len(ifaces) == 0 {
		return nil
	}
	out := make([]protocol.LANInterface, 0, len(ifaces))
	for _, iface := range ifaces {
		out = append(out, protocol.LANInterface{
			Name:      iface.Name,
			IP:        iface.IP,
			Broadcast: iface.Broadcast,
			Subnet:    iface.Subnet,
			MAC:       iface.MAC,
		})
	}
	return out
}

// Netmap peer status never reports physical NIC MAC addresses, so Wake-on-LAN targets must be probed from the peer itself.
func (s *Server) refreshWakePeers(ctx context.Context) {
	mgr := s.wakeManager()
	if mgr == nil || s.node == nil || mgr.Cache == nil {
		return
	}
	peers, err := s.node.Peers(ctx)
	if err != nil {
		return
	}

	type peerProbeOut struct {
		info  *wol.PeerInfo
		relay *wol.RelayPeer
	}
	results := make([]peerProbeOut, len(peers))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)

	for i, peer := range peers {
		wg.Add(1)
		go func(idx int, p tailnet.PeerInfo) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			probe := s.probePeerTailConnectHealth(probeCtx, p)
			cancel()
			if !probe.isTailConnect {
				return
			}
			primary := primaryLAN(probe.lan)
			if primary == nil {
				return
			}
			info := wol.PeerInfo{
				ID:        firstNonEmptyString(p.ID, p.DNSName, p.HostName),
				Name:      firstNonEmptyString(probe.machineName, p.HostName, p.DisplayName),
				DNS:       strings.TrimSuffix(strings.TrimSpace(p.DNSName), "."),
				MAC:       primary.MAC,
				IP:        primary.IP,
				Broadcast: primary.Broadcast,
				Subnet:    primary.Subnet,
				UpdatedAt: time.Now().UTC(),
			}
			out := peerProbeOut{info: &info}
			if p.Online {
				if wakeURL := peerWakeURL(p); wakeURL != "" {
					subnets := make([]string, 0, len(probe.lan))
					for _, iface := range probe.lan {
						if iface.Subnet != "" {
							subnets = append(subnets, iface.Subnet)
						}
					}
					relay := wol.RelayPeer{
						ID:      info.ID,
						Name:    info.Name,
						URL:     wakeURL,
						Online:  true,
						Subnets: subnets,
					}
					out.relay = &relay
				}
			}
			results[idx] = out
		}(i, peer)
	}
	wg.Wait()

	relayPeers := make([]wol.RelayPeer, 0, len(peers))
	s.wakeMu.Lock()
	defer s.wakeMu.Unlock()
	for _, res := range results {
		if res.info != nil {
			mgr.Cache.Upsert(*res.info)
		}
		if res.relay != nil {
			relayPeers = append(relayPeers, *res.relay)
		}
	}

	if len(relayPeers) == 0 {
		if s.wakeRelayManaged {
			mgr.Relay = nil
		}
		return
	}
	s.wakeRelayManaged = true
	transport := &http.Transport{DialContext: s.node.DialContext, DisableKeepAlives: true}
	mgr.Relay = &wol.Relay{Client: &http.Client{
		Timeout: 5 * time.Second, Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	candidates := relayPeers
	mgr.Relay.Peers = func(context.Context) ([]wol.RelayPeer, error) { return candidates, nil }
}

func primaryLAN(lan []protocol.LANInterface) *protocol.LANInterface {
	if len(lan) == 0 {
		return nil
	}
	sorted := append([]protocol.LANInterface(nil), lan...)
	sort.SliceStable(sorted, func(i, j int) bool {
		return lanRank(sorted[i]) < lanRank(sorted[j])
	})
	best := sorted[0]
	return &best
}

func lanRank(iface protocol.LANInterface) int {
	switch {
	case strings.HasPrefix(iface.IP, "192.168."):
		return 0
	case strings.HasPrefix(iface.IP, "10."):
		return 1
	case strings.HasPrefix(iface.IP, "172."):
		return 2
	default:
		return 3
	}
}

func peerWakeURL(peer tailnet.PeerInfo) string {
	for _, ip := range peer.TailnetIPs {
		if !strings.Contains(ip, ":") {
			return "http://" + ip
		}
	}
	if dns := strings.TrimSuffix(strings.TrimSpace(peer.DNSName), "."); dns != "" {
		return "https://" + dns
	}
	return ""
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
