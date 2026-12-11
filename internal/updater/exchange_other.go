//go:build !darwin

package updater

import "errors"

func atomicExchange(first, second string) error {
	return errors.New("atomic app bundle exchange requires macOS")
}
