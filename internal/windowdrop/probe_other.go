//go:build !darwin && !windows

package windowdrop

// NewPlatformProber returns nil: window drops are not supported here.
func NewPlatformProber() Prober { return nil }

// ConsoleUnlocked is false where window drops are not supported.
func ConsoleUnlocked() bool { return false }
