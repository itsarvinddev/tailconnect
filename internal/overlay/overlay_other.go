//go:build !darwin && !linux && !windows

package overlay

func NewPlatformDriver() Driver {
	return NoopDriver{}
}
