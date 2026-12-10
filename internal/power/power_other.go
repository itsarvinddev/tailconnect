//go:build !linux && !darwin && !windows

package power

import "context"

func platformSupported() bool { return false }

func platformInhibit(context.Context, string) (Inhibitor, error) { return nil, ErrUnsupported }

func platformWakeDisplay(context.Context) error { return ErrUnsupported }
