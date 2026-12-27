package rtc

import (
	"fmt"
	"net"
	"sort"
	"strings"
)

func candidateKind(typ, address string) string {
	switch typ {
	case "srflx", "prflx", "relay":
		return typ
	}
	if strings.HasSuffix(address, ".local") {
		return "host-mdns"
	}
	ip := net.ParseIP(address)
	switch {
	case ip == nil:
		return "host"
	case ip.IsLoopback():
		return "host-loopback"
	case IsTailnetIP(ip):
		return "host-tailnet"
	case ip.IsPrivate() || ip.IsLinkLocalUnicast():
		return "host-lan"
	default:
		return "host-public"
	}
}

func remoteCandidateKind(candidate string) string {
	fields := strings.Fields(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(candidate), "a="), "candidate:"))
	if len(fields) < 8 || fields[6] != "typ" {
		return ""
	}
	return candidateKind(fields[7], fields[4])
}

type iceTally struct {
	local, remote map[string]int
}

func (t *iceTally) add(local bool, kind string) {
	if kind == "" {
		return
	}
	side := &t.remote
	if local {
		side = &t.local
	}
	if *side == nil {
		*side = make(map[string]int)
	}
	(*side)[kind]++
}

func (t *iceTally) String() string {
	return "local " + tallySide(t.local) + "; remote " + tallySide(t.remote)
}

func tallySide(counts map[string]int) string {
	if len(counts) == 0 {
		return "none"
	}
	kinds := make([]string, 0, len(counts))
	for kind := range counts {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	parts := make([]string, 0, len(kinds))
	for _, kind := range kinds {
		parts = append(parts, fmt.Sprintf("%s=%d", kind, counts[kind]))
	}
	return strings.Join(parts, " ")
}
