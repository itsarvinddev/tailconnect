// Package capture defines TailAssist's cross-platform screen and system audio
// capture interfaces, including per-app audio exclusion to prevent voice echo
// during integrated Meet calls.
//
// Platform backends (Milestone 2):
//   - macOS (darwin): ScreenCaptureKit + VideoToolbox + SCContentFilter app exclusion
//   - Linux (linux): PipeWire Desktop Portal + VAAPI/NVENC + PipeWire node exclusion
//   - Windows (windows): DXGI Desktop Duplication + MediaFoundation + WASAPI process loopback exclusion
package capture

import (
	"context"
	"errors"
	"time"
)

// ErrNotImplemented indicates the platform capture backend is not yet wired.
var ErrNotImplemented = errors.New("platform capture backend not implemented in scaffold")

// DisplayInfo describes a capturable monitor or virtual display.
type DisplayInfo struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	Width   int     `json:"width"`
	Height  int     `json:"height"`
	Scale   float64 `json:"scale"`
	Primary bool    `json:"primary"`
}

// AudioCaptureConfig controls system audio loopback and echo exclusion.
type AudioCaptureConfig struct {
	Enabled           bool
	ExcludeSelfAudio  bool  // Excludes TailAssist's own Meet playback to prevent echo
	ExcludeProcessIDs []int // Additional process IDs to omit from desktop audio
	SampleRateHz      int
	Channels          int
}

// CaptureOptions configures a capture session.
type CaptureOptions struct {
	DisplayID string
	TargetFPS int
	Codec     string // e.g. "h264", "av1", "vp9"
	Audio     AudioCaptureConfig
}

// VideoFrame represents an encoded or raw captured video frame.
type VideoFrame struct {
	DisplayID string
	Timestamp time.Time
	KeyFrame  bool
	Data      []byte
}

// AudioFrame represents captured desktop audio PCM/Opus samples.
type AudioFrame struct {
	Timestamp time.Time
	Data      []byte
}

// Capturer streams display video and system audio from the host OS.
type Capturer interface {
	BackendName() string
	ListDisplays(ctx context.Context) ([]DisplayInfo, error)
	Start(ctx context.Context, opts CaptureOptions) error
	Stop() error
}
