//go:build !linux && !darwin && !windows

package signaling

import "net/netip"

func sameLoopbackUser(client, server netip.AddrPort) bool { return false }
