//go:build !windows

package display

import "context"

func InstallVirtualDriver(context.Context) error { return ErrUnsupported }
