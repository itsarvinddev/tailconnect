package power

import (
	"context"
	"errors"
)

var ErrUnsupported = errors.New("power management is not supported on this platform")

type Inhibitor interface {
	Release() error
	Backend() string
}

type NoopInhibitor struct{}

func (NoopInhibitor) Release() error { return nil }

func (NoopInhibitor) Backend() string { return "none" }

func Inhibit(ctx context.Context, reason string) Inhibitor {
	inh, err := platformInhibit(ctx, reason)
	if err != nil || inh == nil {
		return NoopInhibitor{}
	}
	return inh
}

func WakeDisplay(ctx context.Context) error {
	return platformWakeDisplay(ctx)
}

func Supported() bool { return platformSupported() }
