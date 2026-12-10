package rtc

import (
	"net"
	"net/netip"
)

// Tailscale assigns every node an IPv4 address from the carrier-grade NAT range
// 100.64.0.0/10 and an IPv6 address from its ULA prefix fd7a:115c:a1e0::/48.
// Both are the only addresses a tailnet peer can reach without a relay, so a
// session that is supposed to stay on the tailnet must never advertise or
// accept anything else.
var (
	tailnetIPv4Prefix = netip.MustParsePrefix("100.64.0.0/10")
	tailnetIPv6Prefix = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
)

// IsTailnetIP reports whether ip belongs to a Tailscale-assigned range.
//
// IPv4-mapped IPv6 addresses (for example ::ffff:100.101.102.103) are
// unwrapped first so a dual-stack socket that reports the v4 address in v6
// form is still recognised.
func IsTailnetIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	addr = addr.Unmap()
	if !addr.IsValid() {
		return false
	}
	if addr.Is4() {
		return tailnetIPv4Prefix.Contains(addr)
	}
	return tailnetIPv6Prefix.Contains(addr)
}

// TailnetIPFilter returns a Pion IP filter that keeps only Tailscale addresses.
//
// allowLoopback additionally keeps 127.0.0.0/8 and ::1, which the local host
// dashboard and the loopback DNS-bypass proxy rely on. Remote candidates are
// never loopback, so callers pass false for the remote filter.
//
// Enforcement is opt-in per room because a public Funnel guest reaches the host
// from the open internet and must keep its public candidates, while a private
// tailnet room should never leak the host's public IP or let media escape the
// WireGuard tunnel.
func TailnetIPFilter(allowLoopback bool) func(net.IP) bool {
	return func(ip net.IP) bool {
		if ip == nil {
			return false
		}
		if IsTailnetIP(ip) {
			return true
		}
		return allowLoopback && ip.IsLoopback()
	}
}
