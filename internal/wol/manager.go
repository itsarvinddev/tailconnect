package wol

import (
	"context"
	"fmt"
	"net"
	"strings"
)

type WakeRequest struct {
	MAC       string
	Broadcast string
	Peer      string
}

type WakeResult struct {
	MAC     string
	Via     string
	Relayed bool
}

type Manager struct {
	Sender *Sender
	Relay  *Relay
	Cache  *PeerCache
}

func NewManager() *Manager {
	return &Manager{
		Sender: NewSender(),
		Cache:  NewPeerCache(),
	}
}

func (m *Manager) LAN() ([]Interface, error) {
	if m == nil || m.Sender == nil {
		return nil, ErrUnavailable
	}
	return m.Sender.Interfaces()
}

func (m *Manager) Wake(ctx context.Context, req WakeRequest) (WakeResult, error) {
	if m == nil || m.Sender == nil {
		return WakeResult{}, ErrUnavailable
	}

	entry, haveEntry := m.lookup(req.Peer)

	macText := strings.TrimSpace(req.MAC)
	if macText == "" {
		if !haveEntry || strings.TrimSpace(entry.MAC) == "" {
			return WakeResult{}, m.notFound(req)
		}
		macText = entry.MAC
	}

	mac, err := ParseMAC(macText)
	if err != nil {
		return WakeResult{}, err
	}

	ifaces, err := m.Sender.Interfaces()
	if err != nil {
		return WakeResult{}, fmt.Errorf("enumerate local interfaces: %w", err)
	}

	if explicit := strings.TrimSpace(req.Broadcast); explicit != "" {
		ip := parseIPv4(explicit)
		if ip == nil {
			return WakeResult{}, fmt.Errorf("%w: %q is not an IPv4 address", ErrBroadcastNotAllowed, explicit)
		}
		if !m.Sender.allow(ip, ifaces) {
			return WakeResult{}, fmt.Errorf("%w: %s is not a broadcast address on this host", ErrBroadcastNotAllowed, ip)
		}
		via, sendErr := m.Sender.Wake(ctx, mac, ip)
		if sendErr != nil {
			return WakeResult{}, sendErr
		}
		return WakeResult{MAC: mac.String(), Via: via}, nil
	}

	subnet := strings.TrimSpace(entry.Subnet)
	if !haveEntry {
		subnet = ""
	}
	if subnet == "" || coveredLocally(ifaces, subnet) {
		via, sendErr := m.Sender.Wake(ctx, mac, nil)
		if sendErr != nil {
			return WakeResult{}, sendErr
		}
		return WakeResult{MAC: mac.String(), Via: via}, nil
	}

	via, relayErr := m.relay(ctx, mac, entry, subnet, ifaces)
	if relayErr != nil {
		return WakeResult{}, relayErr
	}
	return WakeResult{MAC: mac.String(), Via: via, Relayed: true}, nil
}

func (m *Manager) relay(ctx context.Context, mac net.HardwareAddr, entry PeerInfo, subnet string, ifaces []Interface) (string, error) {
	if m.Relay == nil {
		return "", fmt.Errorf("%w: %s is not on any local subnet (this host is on %s) and no relay peer is configured",
			ErrUnreachable, subnet, describeList(subnetNames(ifaces)))
	}

	broadcast := parseIPv4(entry.Broadcast)
	if broadcast == nil {
		broadcast = broadcastForSubnet(subnet)
	}
	if broadcast == nil {
		return "", fmt.Errorf("%w: no broadcast address is known for %s (this host is on %s)",
			ErrUnreachable, subnet, describeList(subnetNames(ifaces)))
	}

	via, err := m.Relay.Wake(ctx, mac, broadcast, subnet)
	if err != nil {
		return "", fmt.Errorf("%w (this host is on %s)", err, describeList(subnetNames(ifaces)))
	}
	return via, nil
}

func (m *Manager) lookup(peer string) (PeerInfo, bool) {
	if m.Cache == nil {
		return PeerInfo{}, false
	}
	query := strings.TrimSpace(peer)
	if query == "" {
		return PeerInfo{}, false
	}
	return m.Cache.Find(query)
}

func (m *Manager) notFound(req WakeRequest) error {
	if strings.TrimSpace(req.Peer) == "" {
		return fmt.Errorf("%w: supply either a mac address or a known peer name", ErrTargetNotFound)
	}
	if m.Cache == nil || m.Cache.Len() == 0 {
		return fmt.Errorf("%w: no peers with a known MAC address have been registered yet", ErrTargetNotFound)
	}
	return fmt.Errorf("%w: no cached MAC address for %q", ErrTargetNotFound, strings.TrimSpace(req.Peer))
}

func coveredLocally(ifaces []Interface, subnet string) bool {
	for _, iface := range ifaces {
		if SubnetsMatch(iface.Subnet, subnet) {
			return true
		}
	}
	return false
}

func subnetNames(ifaces []Interface) []string {
	out := make([]string, 0, len(ifaces))
	for _, iface := range ifaces {
		out = append(out, iface.Subnet)
	}
	return out
}
