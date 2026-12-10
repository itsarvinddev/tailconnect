//go:build !darwin && !linux && !windows

package overlay

// NewPlatformDriver returns the default overlay driver for platforms without
// a native OS overlay bridge (in-app HUD & viewer overlays stay active).
func NewPlatformDriver() Driver {
	return NoopDriver{}
}
