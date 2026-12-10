package wol

import (
	"net"
	"sort"
	"strings"
)

// Interface describes one local IPv4 LAN segment that can carry a magic packet.
//
// The JSON tags are the wire shape GET /api/lan and the "lan" half of
// GET /api/wake/targets expose, so the handler can marshal the slice directly
// instead of maintaining a parallel DTO.
type Interface struct {
	Name      string `json:"interface"`
	IP        string `json:"ip"`
	Broadcast string `json:"broadcast"`
	Subnet    string `json:"subnet"`
	MAC       string `json:"mac,omitempty"`
}

// excludedSubnets are ranges that must never be treated as a wake segment.
//
// 100.64.0.0/10 matters most: it is the Tailscale CGNAT range. Broadcasting a
// magic packet into the tailnet would spray it at every peer on the mesh and
// would never reach a sleeping NIC, which has no tailnet address while it is
// powered down.
var excludedSubnets = mustParseCIDRs(
	"0.0.0.0/8",
	"127.0.0.0/8",
	"169.254.0.0/16",
	"100.64.0.0/10",
	"198.18.0.0/15",
)

// virtualNamePrefixes are interface names that describe a tunnel, a bridge, or
// a container network rather than a physical LAN segment.
//
// A magic packet sent onto one of these either dies in the hypervisor or is
// delivered to a namespace that cannot wake anything, and the resulting
// "sent" would be a lie. Name matching is a heuristic, but it is the only
// signal available without platform-specific ioctls.
var virtualNamePrefixes = []string{
	"lo", "utun", "awdl", "llw", "anpi", "bridge", "wg", "zt",
	"tun", "tap", "gif", "stf", "ipsec", "ppp", "feth", "vmenet",
	"ap", "docker", "veth", "br-",
}

// ifaceAddrs pairs a link-layer interface with the addresses assigned to it.
// Splitting it out is what makes the filtering rules testable: ListInterfaces
// supplies the host's real NICs, tests supply synthetic ones, and neither path
// has to reach into the kernel.
type ifaceAddrs struct {
	iface net.Interface
	addrs []net.Addr
}

// ListInterfaces enumerates the local IPv4 LAN segments this host can wake on.
//
// It never returns an error for an empty result: a machine with no usable LAN
// segment is a normal state (a tailnet-only host), not a failure, and callers
// fall back to relaying through a peer.
func ListInterfaces() ([]Interface, error) {
	links, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	entries := make([]ifaceAddrs, 0, len(links))
	for _, link := range links {
		addrs, addrErr := link.Addrs()
		if addrErr != nil {
			// An interface that cannot report its addresses is not one we can
			// compute a broadcast for; skipping beats failing the whole call.
			continue
		}
		entries = append(entries, ifaceAddrs{iface: link, addrs: addrs})
	}
	return filterInterfaces(entries), nil
}

// filterInterfaces is the pure core of ListInterfaces: it takes link-layer
// interfaces with their addresses and returns the usable IPv4 wake segments,
// sorted by name and deduplicated by broadcast address.
func filterInterfaces(entries []ifaceAddrs) []Interface {
	out := make([]Interface, 0, len(entries))
	for _, entry := range entries {
		if !usableLink(entry.iface) {
			continue
		}
		for _, addr := range entry.addrs {
			ip, ipNet, ok := ipv4Net(addr)
			if !ok || isExcludedIP(ip) {
				continue
			}
			broadcast := directedBroadcast(ip, ipNet.Mask)
			// A /31 or /32 leaves the directed broadcast equal to the host's own
			// address, which is unicast and would be rejected by the sender's
			// guard anyway. Dropping it here keeps the reported set honest.
			if broadcast == nil || !IsValidBroadcast(broadcast) {
				continue
			}
			out = append(out, Interface{
				Name:      entry.iface.Name,
				IP:        ip.String(),
				Broadcast: broadcast.String(),
				Subnet:    ipNet.String(),
				MAC:       entry.iface.HardwareAddr.String(),
			})
		}
	}

	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })

	// Two interfaces on the same broadcast domain (a bonded pair, a Wi-Fi and
	// its wired twin) would otherwise make the host send the same packet twice
	// and report a non-deterministic "via".
	seen := make(map[string]struct{}, len(out))
	deduped := out[:0]
	for _, iface := range out {
		if _, dup := seen[iface.Broadcast]; dup {
			continue
		}
		seen[iface.Broadcast] = struct{}{}
		deduped = append(deduped, iface)
	}
	return deduped
}

// IsValidBroadcast reports whether ip is structurally a broadcast address.
//
// The host part must be all ones, which in practice means a final octet of
// 255. That covers every real wake segment (/24 and larger) and fails closed
// for /25 and narrower links, which cannot host a sleeping machine anyway.
// Loopback, unspecified, multicast, and link-local addresses are rejected
// because a magic packet aimed at any of them is a packet wasted.
func IsValidBroadcast(ip net.IP) bool {
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	if v4.IsUnspecified() || v4.IsLoopback() || v4.IsMulticast() || v4.IsLinkLocalUnicast() {
		return false
	}
	return v4[3] == 0xFF
}

// IsAllowedLocalBroadcast reports whether ip is a destination this host may
// send a magic packet to: the limited broadcast, or the exact directed
// broadcast of one of its own enumerated interfaces.
//
// This is the SSRF/amplification guard. Without it, a caller could name any
// IPv4 address and make the host emit 102 bytes at it, which is both a probe
// primitive and a way to bounce traffic at a third party. A foreign broadcast
// such as 203.0.113.255 is well-formed but not ours, so it is rejected here
// even though IsValidBroadcast accepts it.
func IsAllowedLocalBroadcast(ip net.IP, ifaces []Interface) bool {
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	if v4.Equal(net.IPv4bcast) {
		return true
	}
	if !IsValidBroadcast(v4) {
		return false
	}
	for _, iface := range ifaces {
		if candidate := net.ParseIP(iface.Broadcast); candidate != nil {
			if c4 := candidate.To4(); c4 != nil && c4.Equal(v4) {
				return true
			}
		}
	}
	return false
}

// SubnetsMatch reports whether two CIDR blocks overlap, i.e. whether a host on
// one can reach the other at layer 2. Unparseable input never matches, so a
// malformed peer record fails closed instead of looking reachable.
func SubnetsMatch(a, b string) bool {
	aNet, aOK := parseCIDR(a)
	bNet, bOK := parseCIDR(b)
	if !aOK || !bOK {
		return false
	}
	return aNet.Contains(bNet.IP) || bNet.Contains(aNet.IP)
}

// IPInSubnet reports whether ip falls inside cidr.
func IPInSubnet(ip net.IP, cidr string) bool {
	network, ok := parseCIDR(cidr)
	if !ok || ip == nil {
		return false
	}
	return network.Contains(ip)
}

func usableLink(iface net.Interface) bool {
	if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagRunning == 0 {
		return false
	}
	if iface.Flags&net.FlagLoopback != 0 || iface.Flags&net.FlagPointToPoint != 0 {
		return false
	}
	name := strings.ToLower(strings.TrimSpace(iface.Name))
	for _, prefix := range virtualNamePrefixes {
		if strings.HasPrefix(name, prefix) {
			return false
		}
	}
	return true
}

// ipv4Net extracts a four-byte address and mask from a net.Addr, rejecting
// IPv6 and IPv4-in-IPv6 forms whose 16-byte mask would produce a nonsense
// broadcast.
func ipv4Net(addr net.Addr) (net.IP, *net.IPNet, bool) {
	var ip net.IP
	var mask net.IPMask
	switch v := addr.(type) {
	case *net.IPNet:
		ip, mask = v.IP, v.Mask
	case *net.IPAddr:
		ip = v.IP
	default:
		return nil, nil, false
	}
	v4 := ip.To4()
	if v4 == nil || len(mask) != 4 {
		return nil, nil, false
	}
	return v4, &net.IPNet{IP: v4.Mask(mask), Mask: mask}, true
}

// directedBroadcast computes the subnet's broadcast address from a host
// address and its mask.
func directedBroadcast(ip net.IP, mask net.IPMask) net.IP {
	v4 := ip.To4()
	if len(v4) != 4 || len(mask) != 4 {
		return nil
	}
	out := make(net.IP, 4)
	for i := 0; i < 4; i++ {
		out[i] = v4[i] | ^mask[i]
	}
	return out
}

func isExcludedIP(ip net.IP) bool {
	for _, network := range excludedSubnets {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

func parseCIDR(cidr string) (*net.IPNet, bool) {
	trimmed := strings.TrimSpace(cidr)
	if trimmed == "" {
		return nil, false
	}
	_, network, err := net.ParseCIDR(trimmed)
	if err != nil || network == nil {
		return nil, false
	}
	return network, true
}

// broadcastForSubnet derives a subnet's directed broadcast from its CIDR. The
// relay path needs it when a peer record carries a subnet but no explicit
// broadcast address.
func broadcastForSubnet(cidr string) net.IP {
	network, ok := parseCIDR(cidr)
	if !ok {
		return nil
	}
	v4 := network.IP.To4()
	if len(v4) != 4 || len(network.Mask) != 4 {
		return nil
	}
	return directedBroadcast(v4, network.Mask)
}

func mustParseCIDRs(cidrs ...string) []*net.IPNet {
	out := make([]*net.IPNet, 0, len(cidrs))
	for _, cidr := range cidrs {
		network, ok := parseCIDR(cidr)
		if !ok {
			panic("wol: invalid built-in CIDR " + cidr)
		}
		out = append(out, network)
	}
	return out
}
