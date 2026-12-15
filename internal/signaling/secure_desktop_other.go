//go:build !darwin && !windows && !linux

package signaling

func newSecureDesktopController() secureDesktopController { return nil }
