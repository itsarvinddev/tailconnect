package signaling

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/itsarvinddev/tailassist/internal/protocol"
	"github.com/itsarvinddev/tailassist/internal/tailnet"
	"github.com/itsarvinddev/tailassist/internal/wol"
)

// localLANInterfaces reports the physical IPv4 segments this host can broadcast
// a magic packet on. It is deliberately host-only: the sanitized guest health
// response never includes it.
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

// refreshWakePeers probes online tailnet peers for their LAN topology and
// records it in the Wake-on-LAN cache.
//
// Tailscale never reports MAC addresses, so a wake target can only be learned
// from the machine that owns the NIC. Probing reuses the existing peer health
// cache, so repeated calls stay cheap.
func (s *Server) refreshWakePeers(ctx context.Context) {
	mgr := s.wakeManager()
	if mgr == nil || s.node == nil || mgr.Cache == nil {
		return
	}
	peers, err := s.node.Peers(ctx)
	if err != nil {
		return
	}

	relayPeers := make([]wol.RelayPeer, 0, len(peers))
	for _, peer := range peers {
		probe := s.probePeerTailAssistHealth(ctx, peer)
		if !probe.isTailAssist {
			continue
		}
		primary := primaryLAN(probe.lan)
		if primary == nil {
			continue
		}
		mgr.Cache.Upsert(wol.PeerInfo{
			ID:        firstNonEmptyString(peer.ID, peer.DNSName, peer.HostName),
			Name:      firstNonEmptyString(probe.machineName, peer.HostName, peer.DisplayName),
			DNS:       strings.TrimSuffix(strings.TrimSpace(peer.DNSName), "."),
			MAC:       primary.MAC,
			IP:        primary.IP,
			Broadcast: primary.Broadcast,
			Subnet:    primary.Subnet,
			UpdatedAt: time.Now().UTC(),
		})

		if !peer.Online {
			continue
		}
		url := peerWakeURL(peer)
		if url == "" {
			continue
		}
		subnets := make([]string, 0, len(probe.lan))
		for _, iface := range probe.lan {
			if iface.Subnet != "" {
				subnets = append(subnets, iface.Subnet)
			}
		}
		relayPeers = append(relayPeers, wol.RelayPeer{
			ID:      firstNonEmptyString(peer.ID, peer.DNSName, peer.HostName),
			Name:    firstNonEmptyString(probe.machineName, peer.HostName, peer.DisplayName),
			URL:     url,
			Online:  true,
			Subnets: subnets,
		})
	}

	if mgr.Relay == nil {
		mgr.Relay = &wol.Relay{}
	}
	candidates := relayPeers
	mgr.Relay.Peers = func(context.Context) ([]wol.RelayPeer, error) { return candidates, nil }
}

// primaryLAN picks the segment most likely to be the machine's real LAN: a
// private RFC1918 address beats any other range.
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

// peerWakeURL builds the base URL a relay hop should POST to. Only tailnet
// origins are produced, and the receiving host re-validates the request.
func peerWakeURL(peer tailnet.PeerInfo) string {
	if dns := strings.TrimSuffix(strings.TrimSpace(peer.DNSName), "."); dns != "" {
		return "https://" + dns
	}
	for _, ip := range peer.TailnetIPs {
		if !strings.Contains(ip, ":") {
			return "http://" + ip
		}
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
