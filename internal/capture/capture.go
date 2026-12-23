package capture

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"
)

const (
	defaultMaxCaptureWidth  = 3840
	defaultMaxCaptureHeight = 2160
	hardMaxCaptureWidth     = 7680
	hardMaxCaptureHeight    = 4320
)

var (
	ErrNotImplemented = errors.New("platform capture backend not available on this host")
	ErrNoCaptureTool  = errors.New("no screen capture encoder (ffmpeg) found in PATH")
)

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

type CaptureCapabilities struct {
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

type AudioExclusionPlan struct {
	Mode            string   `json:"mode"`
	ExcludedPIDs    []int    `json:"excluded_pids"`
	ExcludedNodeIDs []string `json:"excluded_node_ids,omitempty"`
	ExcludedBundles []string `json:"excluded_bundles,omitempty"`
}

type AudioCaptureConfig struct {
	Enabled           bool
	ExcludeSelfAudio  bool
	ExcludeProcessIDs []int
	SampleRateHz      int
	Channels          int
}

type CaptureOptions struct {
	DisplayID          string
	TargetFPS          int
	MaxWidth           int
	MaxHeight          int
	Codec              string
	HDR                bool
	Chroma444          bool
	BitrateKbps        int
	AllowTestPattern   bool
	RequireNative      bool
	RequireFreshFrames bool
	ResetPortalToken   bool
	ShowCursor         *bool
	Audio              AudioCaptureConfig
	OnVideoFrame       func(VideoFrame)
	OnAudioFrame       func(AudioFrame)
	OnCaptureFailed    func(reason string)
}

func (o CaptureOptions) EffectiveMaxBounds() (int, int) {
	maxW, maxH := o.MaxWidth, o.MaxHeight
	if maxW <= 0 || maxH <= 0 {
		return defaultMaxCaptureWidth, defaultMaxCaptureHeight
	}
	if maxW > hardMaxCaptureWidth {
		maxW = hardMaxCaptureWidth
	}
	if maxH > hardMaxCaptureHeight {
		maxH = hardMaxCaptureHeight
	}
	return max(2, maxW&^1), max(2, maxH&^1)
}

func (o CaptureOptions) ShowCursorEnabled() bool {
	if o.ShowCursor == nil {
		return true
	}
	return *o.ShowCursor
}

type SignInSource uint8

const (
	OrdinarySource SignInSource = iota
	X11Console
	WaylandLive
	WindowsSecureDesktop
)

type VideoFrame struct {
	SignInSource  SignInSource
	DisplayID     string
	Timestamp     time.Time
	Duration      time.Duration
	KeyFrame      bool
	Chroma444     bool
	Codec         string
	Data          []byte
	EncodeLatency time.Duration
}

type AudioFrame struct {
	Timestamp time.Time
	Duration  time.Duration
	Data      []byte
}

type Capturer interface {
	BackendName() string
	Capabilities(ctx context.Context) CaptureCapabilities
	ListDisplays(ctx context.Context) ([]DisplayInfo, error)
	BuildAudioExclusion(ctx context.Context, cfg AudioCaptureConfig) AudioExclusionPlan
	Start(ctx context.Context, opts CaptureOptions) error
	Stop() error
	IsRunning() bool
}

type KeyframeRequester interface {
	RequestKeyframe() error
}

type CursorVisibilitySetter interface {
	SetShowCursor(show bool) error
}

type LiveTuner interface {
	Tune(fps, bitrateKbps int) error
}

type ResolutionTuner interface {
	TuneWithResolution(fps, bitrateKbps, maxWidth, maxHeight int) error
}

type ScreenPermissionProber interface {
	ScreenRecordingReady(ctx context.Context) (ready bool, known bool)
}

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

func ResolveDisplayID(ctx context.Context, c Capturer, id string) (string, error) {
	if impl, ok := c.(interface {
		ResolveDisplayID(context.Context, string) (string, error)
	}); ok {
		return impl.ResolveDisplayID(ctx, id)
	}
	return id, nil
}

func HasSession(c Capturer) bool {
	if impl, ok := c.(interface{ HasSession() bool }); ok {
		return impl.HasSession()
	}
	return c != nil && c.IsRunning()
}
