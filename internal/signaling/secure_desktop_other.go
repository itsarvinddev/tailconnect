//go:build !darwin && !windows

package signaling

func newSecureDesktopController() secureDesktopController { return nil }
