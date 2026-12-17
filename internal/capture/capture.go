// Package capture implements TailConnect's cross-platform screen and system
// audio capture pipeline, display enumeration, per-app audio echo exclusion,
// and pure-Go IVF frame demuxing for WebRTC VP8/VP9/AV1 streaming.
package capture

import (
	"context"
	"errors"
	"os"
	"strings"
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
	// MacDisplayState is private to host-side display management.
	MacDisplayState    string   `json:"-"`
	Backend            string   `json:"backend"`
	DisplayServer      string   `json:"display_server"`
	HardwareEncoders   []string `json:"hardware_encoders"`
	AudioBackend       string   `json:"audio_backend,omitempty"`
	AudioReady         bool     `json:"audio_ready"`
	AudioExclusionMode string   `json:"audio_exclusion_mode"`
	ExcludedPID        int      `json:"excluded_pid"`
	CaptureReady       bool     `json:"capture_ready"`
	HEVCSupported      bool     `json:"hevc_supported,omitempty"`
	HDRSupported       bool     `json:"hdr_supported,omitempty"`
	AV1Supported       bool     `json:"av1_supported,omitempty"`
	Chroma444Supported bool     `json:"chroma_444_supported,omitempty"`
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
	ExcludeSelfAudio  bool  // Excludes TailConnect's own Meet playback to prevent echo
	ExcludeProcessIDs []int // Additional process IDs to omit from desktop audio
	SampleRateHz      int
	Channels          int
}

// CaptureOptions configures a capture session.
type CaptureOptions struct {
	DisplayID          string
	TargetFPS          int
	MaxWidth           int    // 0 defaults to native display resolution up to 3840x2160
	MaxHeight          int    // 0 defaults to native display resolution up to 3840x2160
	Codec              string // e.g. "auto", "h265_hdr", "h265", "h264", "av1", "vp8"
	HDR                bool   // true requests 10-bit BT.2020 PQ HDR (HEVC Main10) when supported
	Chroma444          bool   // true requests 4:4:4 chroma subsampling for native desktop viewers
	BitrateKbps        int
	AllowTestPattern   bool  // Allows synthetic VP8 test stream on headless hosts
	RequireNative      bool  // macOS: fail if the GUI capture bridge cannot start; never fall back to ffmpeg
	RequireFreshFrames bool  // Disable synthetic frame repetition on Wayland for sign-in
	ResetPortalToken   bool  // Forces Wayland ScreenCast portal picker to re-open
	ShowCursor         *bool // nil defaults to true; false hides host OS cursor from captured video
	Audio              AudioCaptureConfig
	OnVideoFrame       func(VideoFrame)
	OnAudioFrame       func(AudioFrame)
}

// EffectiveMaxBounds returns the maximum output width/height ceiling for a
// capture session, defaulting to 3840x2160 (4K / 3440x1440 ultrawide native)
// when callers omit explicit limits.
func (o CaptureOptions) EffectiveMaxBounds() (int, int) {
	maxW, maxH := o.MaxWidth, o.MaxHeight
	if maxW <= 0 || maxH <= 0 {
		return 3840, 2160
	}
	if maxW > 7680 {
		maxW = 7680
	}
	if maxH > 4320 {
		maxH = 4320
	}
	return max(2, maxW&^1), max(2, maxH&^1)
}

// ShowCursorEnabled returns whether the host OS cursor should be captured in video.
func (o CaptureOptions) ShowCursorEnabled() bool {
	if o.ShowCursor == nil {
		return true
	}
	return *o.ShowCursor
}

// SignInSource identifies the few capture paths usable during OS sign-in.
// The default (including test patterns and repeating sources) is ineligible.
type SignInSource uint8

const (
	OrdinarySource SignInSource = iota
	X11Console
	WaylandLive
	WindowsSecureDesktop
)

// VideoFrame represents an encoded captured video frame ready for WebRTC RTP packetization.
type VideoFrame struct {
	SignInSource SignInSource
	DisplayID    string
	Timestamp    time.Time
	Duration     time.Duration
	KeyFrame     bool
	Chroma444    bool
	Codec        string
	Data         []byte
	// EncodeLatency is the time from capture to encoder output, measured by a
	// native capture helper on its own clock. Zero when the backend cannot
	// tell, which includes every ffmpeg and GStreamer pipeline.
	EncodeLatency time.Duration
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

// ResolutionTuner is optionally implemented by native hardware capturers that
// can also adjust max capture dimensions live in-place without a full stop/start.
type ResolutionTuner interface {
	TuneWithResolution(fps, bitrateKbps, maxWidth, maxHeight int) error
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

// normalizeCaptureCodec keeps auto selection conservative; HEVC/HDR is opted
// into after receiver decoder negotiation rather than inferred blindly.
func normalizeCaptureCodec(codec string) string {
	switch strings.ToLower(strings.TrimSpace(codec)) {
	case "h265_hdr", "hevc_hdr", "hevc_main10", "h265-hdr":
		return "h265_hdr"
	case "hevc", "h265", "video/h265", "video/hevc":
		return "h265"
	case "av1", "video/av1":
		return "av1"
	default:
		return strings.ToLower(strings.TrimSpace(codec))
	}
}

// ResolveDisplayID binds legacy primary aliases to a concrete display before
// a capture request is retained for reconnection or encoder changes.
func ResolveDisplayID(ctx context.Context, c Capturer, id string) (string, error) {
	if impl, ok := c.(interface {
		ResolveDisplayID(context.Context, string) (string, error)
	}); ok {
		return impl.ResolveDisplayID(ctx, id)
	}
	return id, nil
}

// HasSession includes GUI capture waiting to reconnect to its selected display.
// Stop must cancel this work even while IsRunning correctly reports no stream.
func HasSession(c Capturer) bool {
	if impl, ok := c.(interface{ HasSession() bool }); ok {
		return impl.HasSession()
	}
	return c != nil && c.IsRunning()
}
