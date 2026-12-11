//go:build !windows

package updater

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func lockInstallFile(file *os.File) error {
	err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
		return ErrApplyBusy
	}
	return err
}
func unlockInstallFile(file *os.File) error { return unix.Flock(int(file.Fd()), unix.LOCK_UN) }
