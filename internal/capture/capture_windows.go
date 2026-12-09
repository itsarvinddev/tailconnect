//go:build windows

package capture

import "context"

// WindowsCapturer is the Windows DXGI Desktop Duplication + MediaFoundation capture stub.
type WindowsCapturer struct{}

// NewPlatformCapturer returns the Windows DXGI capturer stub.
func NewPlatformCapturer() Capturer {
	return &WindowsCapturer{}
}

func (c *WindowsCapturer) BackendName() string { return "windows-dxgi-mediafoundation" }

func (c *WindowsCapturer) ListDisplays(_ context.Context) ([]DisplayInfo, error) {
	return nil, ErrNotImplemented
}

func (c *WindowsCapturer) Start(_ context.Context, _ CaptureOptions) error {
	return ErrNotImplemented
}

func (c *WindowsCapturer) Stop() error { return nil }
