//go:build !darwin

package remoteunlock

import (
	"context"
	"github.com/itsarvinddev/tailconnect/internal/capture"
)

type unsupportedBridge struct{}

func newPlatformBridge() bridge { return unsupportedBridge{} }
func (unsupportedBridge) Call(context.Context, request) (response, error) {
	return response{}, ErrUnsupported
}
func (unsupportedBridge) SetFrameHandler(func(capture.VideoFrame)) {}
func (unsupportedBridge) Close() error                             { return nil }
