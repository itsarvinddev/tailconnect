//go:build slim_agent && !windows

package main

import (
	"os"
	"syscall"
)

func execDesktopDaemon(desktopBin string, args []string) error {
	argv := make([]string, 0, len(args)+1)
	argv = append(argv, desktopBin)
	argv = append(argv, args...)
	return syscall.Exec(desktopBin, argv, os.Environ())
}
