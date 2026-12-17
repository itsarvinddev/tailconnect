//go:build unix

package wol

import (
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

// Go does not set SO_BROADCAST on UDP sockets, and Unix kernels reject broadcast writes with EACCES unless it is enabled.
func enableBroadcast(conn *net.UDPConn) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return fmt.Errorf("raw connection: %w", err)
	}
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		sockErr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_BROADCAST, 1)
	}); err != nil {
		return fmt.Errorf("socket control: %w", err)
	}
	if sockErr != nil {
		return fmt.Errorf("set SO_BROADCAST: %w", sockErr)
	}
	return nil
}
