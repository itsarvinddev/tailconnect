package rtc

import (
	"net"
	"net/netip"
)

var (
	tailnetIPv4Prefix = netip.MustParsePrefix("100.64.0.0/10")
	tailnetIPv6Prefix = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
)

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

// A private room's media must stay on this computer or the tailnet even when the other side is a local browser.
func sameMachineIPFilter() func(net.IP) bool {
	return func(ip net.IP) bool {
		if ip == nil {
			return false
		}
		if ip.IsLoopback() || IsTailnetIP(ip) {
			return true
		}
		addrs, err := net.InterfaceAddrs()
		if err != nil {
			return false
		}
		for _, addr := range addrs {
			if ipNet, ok := addr.(*net.IPNet); ok && ipNet.IP.Equal(ip) {
				return true
			}
		}
		return false
	}
}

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
