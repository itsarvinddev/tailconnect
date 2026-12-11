//go:build darwin

package updater

import "golang.org/x/sys/unix"

// APFS/HFS+ exchange entire app bundles atomically, preserving signed bytes and
// avoiding a moment when the application path does not exist.
func atomicExchange(first, second string) error {
	return unix.RenameatxNp(unix.AT_FDCWD, first, unix.AT_FDCWD, second, unix.RENAME_SWAP)
}
