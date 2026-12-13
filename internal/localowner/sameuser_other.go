//go:build !linux && !darwin && !windows

package localowner

import "net/netip"

func sameUser(client, server netip.AddrPort) bool { return false }
