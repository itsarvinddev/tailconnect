//go:build darwin

package capture

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itsarvinddev/tailassist/internal/display"
)

type darwinBenchRow struct {
	Profile            string  `json:"profile"`
	Codec              string  `json:"codec"`
	Width              int     `json:"width"`
	Height             int     `json:"height"`
	TargetFPS          int     `json:"target_fps"`
	BitrateKbps        int     `json:"bitrate_kbps"`
	FirstKeyframeMs    float64 `json:"first_keyframe_ms"`
	Keyframes          int     `json:"keyframes"`
	TotalFrames        int     `json:"total_frames"`
	AvgKeyframeKiB     float64 `json:"avg_keyframe_kib"`
	KeyframeLatencyP50 float64 `json:"keyframe_latency_p50_ms"`
	KeyframeLatencyP95 float64 `json:"keyframe_latency_p95_ms"`
	EffectiveMbps      float64 `json:"effective_mbps"`
}

// TestDarwinHardwareCaptureBenchmark benchmarks real Apple Silicon
// ScreenCaptureKit + VideoToolbox H.264 and HEVC encoding on a process-owned
// virtual display (never touching the user's primary display).
// Skipped unless TAILASSIST_HW_BENCH=1 and TAILASSIST_DARWIN_CAPTURE_SOCK are set.
func TestDarwinHardwareCaptureBenchmark(t *testing.T) {
	if os.Getenv("TAILASSIST_HW_BENCH") != "1" {
		t.Skip("set TAILASSIST_HW_BENCH=1 to run Apple Silicon VideoToolbox benchmark")
	}
	if strings.TrimSpace(os.Getenv("TAILASSIST_DARWIN_CAPTURE_SOCK")) == "" {
		t.Skip("TAILASSIST_DARWIN_CAPTURE_SOCK must point to an isolated capture bridge")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	displays := display.NewManager()
	t.Cleanup(func() {
		_ = displays.Close()
	})

	capturer := NewPlatformCapturer()
	t.Cleanup(func() {
		_ = capturer.Stop()
	})

	caps := capturer.Capabilities(ctx)
	t.Logf("Capture capabilities: backend=%s ready=%v hevc=%v hdr=%v encoders=%v",
		caps.Backend, caps.CaptureReady, caps.HEVCSupported, caps.HDRSupported, caps.HardwareEncoders)
	if !caps.CaptureReady {
		t.Fatalf("native capture bridge not ready: %s", caps.PermissionsHint)
	}

	modes := []struct {
		name        string
		width       int
		height      int
		hz          float64
		bitrateKbps int
	}{
		{"1080p60", 1920, 1080, 60, 8000},
		{"1080p120", 1920, 1080, 120, 14000},
		{"1440p60", 2560, 1440, 60, 12000},
		{"4K60", 3840, 2160, 60, 20000},
	}

	codecs := []string{"h264"}
	if caps.HEVCSupported {
		codecs = append(codecs, "h265")
	}

	var results []darwinBenchRow

	for _, m := range modes {
		owned, err := displays.Create(ctx, display.Mode{
			Width:     m.width,
			Height:    m.height,
			Scale:     1,
			RefreshHz: m.hz,
		})
		if err != nil {
			t.Fatalf("create owned virtual display %s: %v", m.name, err)
		}
		targetDisplayID := resolveOwnedBridgeDisplayID(t, ctx, capturer, owned)

		for _, codec := range codecs {
			row := runSingleDarwinCaptureProfile(t, ctx, capturer, targetDisplayID, m.name, codec, m.width, m.height, int(m.hz), m.bitrateKbps)
			results = append(results, row)
		}

		if err := displays.Remove(ctx, owned.ID); err != nil {
			t.Fatalf("remove owned virtual display %s: %v", m.name, err)
		}
		time.Sleep(250 * time.Millisecond)
	}

	raw, _ := json.MarshalIndent(map[string]any{
		"capabilities": caps,
		"benchmarks":   results,
	}, "", "  ")
	t.Logf("APPLE_SILICON_HW_BENCH_JSON:\n%s", raw)
}

func resolveOwnedBridgeDisplayID(t *testing.T, ctx context.Context, c Capturer, owned display.Display) string {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		list, err := c.ListDisplays(ctx)
		if err == nil {
			for _, d := range list {
				if !d.Primary && d.Width == owned.Current.Width && d.Height == owned.Current.Height {
					return d.ID
				}
			}
			// Fallback: if multiple displays exist, pick the last non-primary one matching bounds.
			for i := len(list) - 1; i >= 0; i-- {
				if !list[i].Primary {
					return list[i].ID
				}
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("owned virtual display %s (%dx%d) never appeared in capture bridge", owned.ID, owned.Current.Width, owned.Current.Height)
	return ""
}

func runSingleDarwinCaptureProfile(
	t *testing.T,
	ctx context.Context,
	capturer Capturer,
	displayID, profile, codec string,
	width, height, fps, bitrateKbps int,
) darwinBenchRow {
	t.Helper()
	var (
		mu              sync.Mutex
		totalFrames     int
		totalBytes      int64
		keyframes       int
		keyframeBytes   int64
		firstKFAt       time.Time
		pendingKFReqAt  time.Time
		kfLatenciesMs   []float64
		kfNotify        = make(chan struct{}, 32)
	)
	showCursor := false
	startAt := time.Now()
	opts := CaptureOptions{
		DisplayID:     displayID,
		TargetFPS:     fps,
		MaxWidth:      width,
		MaxHeight:     height,
		BitrateKbps:   bitrateKbps,
		Codec:         codec,
		ShowCursor:    &showCursor,
		RequireNative: true,
		OnVideoFrame: func(frame VideoFrame) {
			now := time.Now()
			mu.Lock()
			totalFrames++
			totalBytes += int64(len(frame.Data))
			if frame.KeyFrame {
				keyframes++
				keyframeBytes += int64(len(frame.Data))
				if firstKFAt.IsZero() {
					firstKFAt = now
				}
				if !pendingKFReqAt.IsZero() {
					kfLatenciesMs = append(kfLatenciesMs, float64(now.Sub(pendingKFReqAt).Microseconds())/1000.0)
					pendingKFReqAt = time.Time{}
				}
				select {
				case kfNotify <- struct{}{}:
				default:
				}
			}
			mu.Unlock()
		},
	}

	if err := capturer.Start(ctx, opts); err != nil {
		t.Fatalf("%s/%s Start failed: %v", profile, codec, err)
	}
	defer func() {
		_ = capturer.Stop()
		time.Sleep(150 * time.Millisecond)
	}()

	kr, ok := capturer.(KeyframeRequester)
	if !ok {
		t.Fatalf("%s/%s capturer missing KeyframeRequester", profile, codec)
	}

	// Request initial IDR keyframe and wait for arrival.
	_ = kr.RequestKeyframe()
	select {
	case <-kfNotify:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s/%s timed out waiting for first IDR keyframe", profile, codec)
	}

	// Measure 12 hardware VideoToolbox IDR encode cycles on the owned display.
	const rounds = 12
	for range rounds {
		// Drain any queued notifications.
		for len(kfNotify) > 0 {
			<-kfNotify
		}
		mu.Lock()
		pendingKFReqAt = time.Now()
		mu.Unlock()
		if err := kr.RequestKeyframe(); err != nil {
			t.Fatalf("%s/%s RequestKeyframe failed: %v", profile, codec, err)
		}
		select {
		case <-kfNotify:
		case <-time.After(3 * time.Second):
			t.Fatalf("%s/%s timed out waiting for requested IDR", profile, codec)
		}
		time.Sleep(35 * time.Millisecond)
	}

	elapsed := time.Since(startAt)
	mu.Lock()
	defer mu.Unlock()

	slices.Sort(kfLatenciesMs)
	p50 := percentileFloat(kfLatenciesMs, 50)
	p95 := percentileFloat(kfLatenciesMs, 95)
	avgKFKiB := 0.0
	if keyframes > 0 {
		avgKFKiB = float64(keyframeBytes) / float64(keyframes) / 1024.0
	}
	effMbps := 0.0
	if elapsed > 0 {
		effMbps = (float64(totalBytes) * 8.0) / elapsed.Seconds() / 1e6
	}
	return darwinBenchRow{
		Profile:            fmt.Sprintf("%s/%s", profile, codec),
		Codec:              codec,
		Width:              width,
		Height:             height,
		TargetFPS:          fps,
		BitrateKbps:        bitrateKbps,
		FirstKeyframeMs:    round2(float64(firstKFAt.Sub(startAt).Microseconds()) / 1000.0),
		Keyframes:          keyframes,
		TotalFrames:        totalFrames,
		AvgKeyframeKiB:     round2(avgKFKiB),
		KeyframeLatencyP50: round2(p50),
		KeyframeLatencyP95: round2(p95),
		EffectiveMbps:      round2(effMbps),
	}
}

func percentileFloat(sorted []float64, pct int) float64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := (len(sorted) - 1) * pct / 100
	return sorted[idx]
}

func round2(v float64) float64 {
	return float64(int(v*100+0.5)) / 100.0
}
