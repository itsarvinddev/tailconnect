//go:build !unix && !windows

package wol

import (
	"fmt"
	"net"
	"runtime"
)

// enableBroadcast fails on platforms without a known socket-option binding.
//
// Failing loudly beats sending a packet that the OS may silently drop: the
// caller reports an unreachable target instead of a wake that never happened.
func enableBroadcast(_ *net.UDPConn) error {
	return fmt.Errorf("SO_BROADCAST is not implemented for %s", runtime.GOOS)
}
