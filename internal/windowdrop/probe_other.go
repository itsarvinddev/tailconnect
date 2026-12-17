//go:build !darwin && !windows

package windowdrop

func NewPlatformProber() Prober { return nil }

func ConsoleUnlocked() bool { return false }
