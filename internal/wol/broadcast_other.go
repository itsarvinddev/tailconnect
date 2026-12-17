//go:build !unix && !windows

package wol

import (
	"fmt"
	"net"
	"runtime"
)

func enableBroadcast(_ *net.UDPConn) error {
	return fmt.Errorf("SO_BROADCAST is not implemented for %s", runtime.GOOS)
}
