//go:build !windows && !darwin

package privacy

import "fmt"

const (
	otherBackendName     = "unsupported"
	otherUnsupportedHint = "Privacy screen is supported on macOS and Windows desktop hosts."
)

type unsupportedDriver struct{}

func newPlatformDriver() Driver {
	return unsupportedDriver{}
}

func (unsupportedDriver) Status() Status {
	return Status{
		Supported: false,
		Enabled:   false,
		Backend:   otherBackendName,
		Hint:      otherUnsupportedHint,
	}
}

func (unsupportedDriver) SetEnabled(enabled bool) error {
	if !enabled {
		return nil
	}
	return fmt.Errorf("%w: %s", ErrUnsupported, otherUnsupportedHint)
}

func (unsupportedDriver) Close() error {
	return nil
}
