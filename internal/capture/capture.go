// Package capture implements TailAssist's cross-platform screen and system
// audio capture pipeline, display enumeration, per-app audio echo exclusion,
// and pure-Go IVF frame demuxing for WebRTC VP8/VP9/AV1 streaming.
package capture

import (
	"context"
	"errors"
	"os"
	"time"
)

var (
	// ErrNotImplemented indicates a platform backend requires native permissions or tools.
	ErrNotImplemented = errors.New("platform capture backend not available on this host")
	// ErrNoCaptureTool indicates no screen capture encoder (ffmpeg/gstreamer) was found on PATH.
	ErrNoCaptureTool = errors.New("no screen capture encoder (ffmpeg) found in PATH")
)

// DisplayInfo describes a capturable monitor or virtual display.
type DisplayInfo struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	X       int     `json:"x"`
	Y       int     `json:"y"`
	Width   int     `json:"width"`
	Height  int     `json:"height"`
	Scale   float64 `json:"scale"`
	Primary bool    `json:"primary"`
}

// CaptureCapabilities summarizes detected display server, encoders, and
// per-app audio echo exclusion configuration on the current host.
type CaptureCapabilities struct {
	Backend            string   `json:"backend"`
	DisplayServer      string   `json:"display_server"`
	HardwareEncoders   []string `json:"hardware_encoders"`
	AudioBackend       string   `json:"audio_backend,omitempty"`
	AudioReady         bool     `json:"audio_ready"`
	AudioExclusionMode string   `json:"audio_exclusion_mode"`
	ExcludedPID        int      `json:"excluded_pid"`
	CaptureReady       bool     `json:"capture_ready"`
	PermissionsHint    string   `json:"permissions_hint,omitempty"`
}

// AudioExclusionPlan describes which OS audio nodes/processes are excluded from
// desktop loopback capture so Meet participants never hear their own voices echoed.
type AudioExclusionPlan struct {
	Mode            string   `json:"mode"`
	ExcludedPIDs    []int    `json:"excluded_pids"`
	ExcludedNodeIDs []string `json:"excluded_node_ids,omitempty"`
	ExcludedBundles []string `json:"excluded_bundles,omitempty"`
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
	DisplayID        string
	TargetFPS        int
	Codec            string // e.g. "vp8", "h264", "av1"
	BitrateKbps      int
	AllowTestPattern bool  // Allows synthetic VP8 test stream on headless hosts
	ResetPortalToken bool  // Forces Wayland ScreenCast portal picker to re-open
	ShowCursor       *bool // nil defaults to true; false hides host OS cursor from captured video
	Audio            AudioCaptureConfig
	OnVideoFrame     func(VideoFrame)
	OnAudioFrame     func(AudioFrame)
}

// ShowCursorEnabled returns whether the host OS cursor should be captured in video.
func (o CaptureOptions) ShowCursorEnabled() bool {
	if o.ShowCursor == nil {
		return true
	}
	return *o.ShowCursor
}

// VideoFrame represents an encoded captured video frame ready for WebRTC RTP packetization.
type VideoFrame struct {
	DisplayID string
	Timestamp time.Time
	Duration  time.Duration
	KeyFrame  bool
	Codec     string
	Data      []byte
}

// AudioFrame represents captured desktop audio PCM/Opus samples.
type AudioFrame struct {
	Timestamp time.Time
	Duration  time.Duration
	Data      []byte
}

// Capturer streams display video and system audio from the host OS.
type Capturer interface {
	BackendName() string
	Capabilities(ctx context.Context) CaptureCapabilities
	ListDisplays(ctx context.Context) ([]DisplayInfo, error)
	BuildAudioExclusion(ctx context.Context, cfg AudioCaptureConfig) AudioExclusionPlan
	Start(ctx context.Context, opts CaptureOptions) error
	Stop() error
	IsRunning() bool
}

// KeyframeRequester is optionally implemented by native hardware capturers
// that can emit an immediate IDR keyframe when a viewer joins or sends RTCP PLI.
type KeyframeRequester interface {
	RequestKeyframe() error
}

// CursorVisibilitySetter is optionally implemented by capturers that support
// showing or hiding the host OS cursor in the captured screen stream.
type CursorVisibilitySetter interface {
	SetShowCursor(show bool) error
}

// LiveTuner is optionally implemented by native hardware capturers (such as
// macOS ScreenCaptureKit + VideoToolbox) that can adjust FPS and bitrate
// in-place without tearing down or restarting the capture pipeline.
type LiveTuner interface {
	Tune(fps, bitrateKbps int) error
}

// ScreenPermissionProber is optionally implemented on platforms (like macOS)
// where OS Screen Recording permission can be checked directly without starting
// a capture stream.
type ScreenPermissionProber interface {
	ScreenRecordingReady(ctx context.Context) (ready bool, known bool)
}

// NormalizedExcludedPIDs merges os.Getpid() (when ExcludeSelfAudio is true) with
// caller-supplied PIDs without duplicates.
func NormalizedExcludedPIDs(cfg AudioCaptureConfig) []int {
	seen := make(map[int]struct{})
	var out []int
	if cfg.ExcludeSelfAudio {
		self := os.Getpid()
		seen[self] = struct{}{}
		out = append(out, self)
	}
	for _, pid := range cfg.ExcludeProcessIDs {
		if pid <= 0 {
			continue
		}
		if _, exists := seen[pid]; !exists {
			seen[pid] = struct{}{}
			out = append(out, pid)
		}
	}
	return out
}
