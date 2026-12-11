//go:build windows

package updater

import (
	"errors"
	"os"
	"syscall"
)

const (
	winErrAccessDenied     syscall.Errno = 5
	winErrSharingViolation syscall.Errno = 32
	winErrLockViolation    syscall.Errno = 33
)

// isRetryableRenameError returns true only for transient Windows file-lock
// errors while a departing executable releases its image mapping. Permanent
// errors (missing path, disk full, injected test failure) fail immediately so
// rollback triggers without stalling.
func isRetryableRenameError(err error) bool {
	if errors.Is(err, os.ErrPermission) {
		return true
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno == winErrAccessDenied || errno == winErrSharingViolation || errno == winErrLockViolation
	}
	return false
}
