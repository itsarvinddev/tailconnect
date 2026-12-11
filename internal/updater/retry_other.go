//go:build !windows

package updater

func isRetryableRenameError(error) bool { return false }
