//go:build darwin

package remoteunlock

import (
	"context"
	"os"
	"path/filepath"
	"sync"

	"github.com/itsarvinddev/tailconnect/internal/capture"
)

func newPlatformBridge() bridge {
	exe, err := os.Executable()
	if err != nil {
		return &darwinBridge{process: &processBridge{path: ""}}
	}
	return &darwinBridge{process: &processBridge{path: filepath.Join(filepath.Dir(exe), "tailassist-unlock-client")}}
}

// Service Management registration must execute in the actual GUI application.
// The auxiliary signed CLI remains the authenticated XPC client for status and
// all short-lived control operations.
type darwinBridge struct {
	process      *processBridge
	capturerOnce sync.Once
	capturer     capture.Capturer
}

func (d *darwinBridge) screenCapturer() capture.Capturer {
	d.capturerOnce.Do(func() {
		d.capturer = capture.NewPlatformCapturer()
	})
	return d.capturer
}

func (d *darwinBridge) Call(ctx context.Context, r request) (response, error) {
	switch r.Operation {
	case "register", "unregister", "open_settings":
		return callNativeSetup(ctx, r)
	default:
		out, err := d.process.Call(ctx, r)
		if r.Operation == "status" && err == nil && out.OK && out.Status.Connected {
			// A LaunchDaemon must not invoke WindowServer capture APIs. Screen
			// permission belongs to the existing signed GUI capture bridge.
			if prober, ok := d.screenCapturer().(capture.ScreenPermissionProber); ok {
				ready, known := prober.ScreenRecordingReady(ctx)
				out.Status.CaptureReady = known && ready
			} else {
				out.Status.CaptureReady = false
			}
			if out.Status.Hint == "" && !out.Status.CaptureReady {
				out.Status.Hint = "Open the signed native app and grant it Screen Recording permission in System Settings."
			}
		}
		return out, err
	}
}
func (d *darwinBridge) SetFrameHandler(fn func(capture.VideoFrame)) { d.process.SetFrameHandler(fn) }
func (d *darwinBridge) SetDisconnectHandler(fn func())              { d.process.SetDisconnectHandler(fn) }
func (d *darwinBridge) Close() error                                { return d.process.Close() }
