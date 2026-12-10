//go:build windows

package wol

import (
	"fmt"
	"net"

	"golang.org/x/sys/windows"
)

// enableBroadcast turns on SO_BROADCAST for conn.
//
// Windows returns WSAEACCES from send() rather than from connect(), so the
// option has to be set on the descriptor before the first write.
func enableBroadcast(conn *net.UDPConn) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return fmt.Errorf("raw connection: %w", err)
	}
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		sockErr = windows.SetsockoptInt(windows.Handle(fd), windows.SOL_SOCKET, windows.SO_BROADCAST, 1)
	}); err != nil {
		return fmt.Errorf("socket control: %w", err)
	}
	if sockErr != nil {
		return fmt.Errorf("set SO_BROADCAST: %w", sockErr)
	}
	return nil
}
