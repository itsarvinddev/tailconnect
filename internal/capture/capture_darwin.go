//go:build darwin

package capture

import "context"

// DarwinCapturer is the macOS ScreenCaptureKit + VideoToolbox capture stub.
type DarwinCapturer struct{}

// NewPlatformCapturer returns the macOS ScreenCaptureKit capturer stub.
func NewPlatformCapturer() Capturer {
	return &DarwinCapturer{}
}

func (c *DarwinCapturer) BackendName() string { return "darwin-screencapturekit-videotoolbox" }

func (c *DarwinCapturer) ListDisplays(_ context.Context) ([]DisplayInfo, error) {
	return nil, ErrNotImplemented
}

func (c *DarwinCapturer) Start(_ context.Context, _ CaptureOptions) error {
	return ErrNotImplemented
}

func (c *DarwinCapturer) Stop() error { return nil }
