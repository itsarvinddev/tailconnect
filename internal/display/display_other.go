//go:build !linux && !darwin && !windows

package display

func newBackend() backend {
	return &unsupportedBackend{"unsupported", "Display management is unavailable on this operating system."}
}
