package wol

import (
	"context"
	"fmt"
	"net"
	"strings"
)

// WakeRequest is one wake instruction as the API layer receives it.
//
// All three fields are optional on the wire, but at least one of MAC or Peer
// must resolve to a hardware address.
type WakeRequest struct {
	MAC       string
	Broadcast string
	Peer      string
}

// WakeResult describes a magic packet that was successfully put on a wire.
type WakeResult struct {
	MAC     string
	Via     string
	Relayed bool
}

// Manager ties the three wake primitives together: a peer cache to resolve
// names to MACs, a sender for segments this host is on, and a relay for
// segments it is not.
//
// It is the only type the signaling layer needs to hold, which keeps the
// handler free of routing policy.
type Manager struct {
	Sender *Sender
	Relay  *Relay
	Cache  *PeerCache
}

// NewManager returns a Manager with production defaults and an empty cache.
func NewManager() *Manager {
	return &Manager{
		Sender: NewSender(),
		Cache:  NewPeerCache(),
	}
}

// LAN returns the local wake segments.
func (m *Manager) LAN() ([]Interface, error) {
	if m == nil || m.Sender == nil {
		return nil, ErrUnavailable
	}
	return m.Sender.Interfaces()
}

// Wake resolves the target and sends the magic packet, locally when this host
// shares the target's LAN and through a relay peer when it does not.
//
// A relay is only attempted when the target's subnet is actually known: with
// no subnet there is nothing to match a peer against, so the packet is
// broadcast on every local segment instead. That keeps a bare
// {"mac":"…"} request working on the common case — the device is on the same
// wire as the host — instead of failing with a confusing relay error.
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
		// The sender re-checks this, but rejecting here keeps the error tied to
		// the caller's input rather than to an internal socket failure.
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
