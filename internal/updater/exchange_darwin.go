//go:build darwin

package updater

import "golang.org/x/sys/unix"

// RENAME_SWAP atomically exchanges two app bundles in place, whereas POSIX rename cannot replace a non-empty directory.
func atomicExchange(first, second string) error {
	return unix.RenameatxNp(unix.AT_FDCWD, first, unix.AT_FDCWD, second, unix.RENAME_SWAP)
}
