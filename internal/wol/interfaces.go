package wol

import (
	"net"
	"sort"
	"strings"
)

type Interface struct {
	Name      string `json:"interface"`
	IP        string `json:"ip"`
	Broadcast string `json:"broadcast"`
	Subnet    string `json:"subnet"`
	MAC       string `json:"mac,omitempty"`
}

const (
	cidrUnspecified = "0.0.0.0/8"
	cidrLoopback    = "127.0.0.0/8"
	cidrLinkLocal   = "169.254.0.0/16"
	cidrCGNAT       = "100.64.0.0/10"
	cidrBenchmark   = "198.18.0.0/15"
)

var excludedSubnets = mustParseCIDRs(
	cidrUnspecified,
	cidrLoopback,
	cidrLinkLocal,
	cidrCGNAT,
	cidrBenchmark,
)

var virtualNamePrefixes = []string{
	"lo", "utun", "awdl", "llw", "anpi", "bridge", "wg", "zt",
	"tun", "tap", "gif", "stf", "ipsec", "ppp", "feth", "vmenet",
	"ap", "docker", "veth", "br-",
}

type ifaceAddrs struct {
	iface net.Interface
	addrs []net.Addr
}

func ListInterfaces() ([]Interface, error) {
	links, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	entries := make([]ifaceAddrs, 0, len(links))
	for _, link := range links {
		addrs, addrErr := link.Addrs()
		if addrErr != nil {
			continue
		}
		entries = append(entries, ifaceAddrs{iface: link, addrs: addrs})
	}
	return filterInterfaces(entries), nil
}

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
	return dedupeByBroadcast(out)
}

func dedupeByBroadcast(ifaces []Interface) []Interface {
	seen := make(map[string]struct{}, len(ifaces))
	deduped := ifaces[:0]
	for _, iface := range ifaces {
		if _, dup := seen[iface.Broadcast]; dup {
			continue
		}
		seen[iface.Broadcast] = struct{}{}
		deduped = append(deduped, iface)
	}
	return deduped
}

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

func SubnetsMatch(a, b string) bool {
	aNet, aOK := parseCIDR(a)
	bNet, bOK := parseCIDR(b)
	if !aOK || !bOK {
		return false
	}
	return aNet.Contains(bNet.IP) || bNet.Contains(aNet.IP)
}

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
