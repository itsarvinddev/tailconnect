//go:build !linux

package macunlock

func New() Viewer { return nil }
