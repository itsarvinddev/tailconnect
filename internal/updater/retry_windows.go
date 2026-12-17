//go:build windows

package updater

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

// Windows NTFS releases exiting executable image mappings asynchronously, causing transient access, sharing, and lock errors on rename.
func isRetryableRenameError(err error) bool {
	if errors.Is(err, os.ErrPermission) {
		return true
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno == windows.ERROR_ACCESS_DENIED || errno == windows.ERROR_SHARING_VIOLATION || errno == windows.ERROR_LOCK_VIOLATION
	}
	return false
}
