//go:build unix

package wol

import (
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

// enableBroadcast turns on SO_BROADCAST for conn.
//
// Go never sets this option itself, and without it the kernel rejects a
// datagram addressed to a broadcast address with EACCES. Setting it
// explicitly — rather than hoping a platform happens to permit broadcast by
// default — is what makes the sender behave identically everywhere.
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
