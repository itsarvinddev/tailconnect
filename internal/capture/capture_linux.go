//go:build linux

package capture

import "context"

// LinuxCapturer is the Linux PipeWire + VAAPI/NVENC capture stub.
type LinuxCapturer struct{}

// NewPlatformCapturer returns the Linux PipeWire capturer stub.
func NewPlatformCapturer() Capturer {
	return &LinuxCapturer{}
}

func (c *LinuxCapturer) BackendName() string { return "linux-pipewire-vaapi" }

func (c *LinuxCapturer) ListDisplays(_ context.Context) ([]DisplayInfo, error) {
	return nil, ErrNotImplemented
}

func (c *LinuxCapturer) Start(_ context.Context, _ CaptureOptions) error {
	return ErrNotImplemented
}

func (c *LinuxCapturer) Stop() error { return nil }
