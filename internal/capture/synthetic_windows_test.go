//go:build windows

package capture

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestWindowsSyntheticCapture(t *testing.T) {
	mode := os.Getenv("TAILCONNECT_WIN_CAPTURE_SMOKE")
	arg := "--synthetic"
	switch mode {
	case "":
		t.Skip("set TAILCONNECT_WIN_CAPTURE_SMOKE=warp or hardware and TAILCONNECT_WIN_CAPTURE_BIN")
	case "warp":
	case "hardware":
		arg = "--synthetic-gpu"
	default:
		t.Fatalf("invalid TAILCONNECT_WIN_CAPTURE_SMOKE %q", mode)
	}
	helper := os.Getenv("TAILCONNECT_WIN_CAPTURE_BIN")
	if !filepath.IsAbs(helper) {
		t.Fatal("set TAILCONNECT_WIN_CAPTURE_BIN to the absolute helper path")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	sess, err := startWinNativeBridgeSession(ctx, helper, []string{arg, "--codec", "h264", "--fps", "30", "--bitrate", "2000"}, "synthetic", func(cmd *exec.Cmd) { cmd.Stderr = os.Stderr })
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if t.Failed() {
			cancel()
		}
		if err := sess.Close(); err != nil {
			t.Errorf("helper shutdown: %v", err)
		}
	}()
	start := time.Now()
	read := func() VideoFrame {
		t.Helper()
		f, err := sess.NextFrame()
		if err != nil {
			t.Fatalf("read TAWF: %v (context %v)", err, ctx.Err())
		}
		decoded, err := NewH264Reader(bytes.NewReader(f.Data)).NextFrame("synthetic", f.Duration)
		if err != nil || f.Codec != "h264" || decoded.KeyFrame != f.KeyFrame {
			t.Fatalf("TAWF did not match Annex B payload, codec=%q key=%v IDR=%v err=%v", f.Codec, f.KeyFrame, decoded.KeyFrame, err)
		}
		if f.EncodeLatency <= 0 || f.EncodeLatency > 5*time.Second {
			t.Fatalf("frame reported capture to encode time %s", f.EncodeLatency)
		}
		return f
	}
	first := read()
	if !first.KeyFrame || first.Duration != 33333*time.Microsecond {
		t.Fatalf("first frame key=%v duration=%s", first.KeyFrame, first.Duration)
	}
	t.Logf("D3D11 %s and Media Foundation H.264 first IDR after %v", mode, time.Since(start))
	if err := sess.Tune(1500, 10); err != nil {
		t.Fatal(err)
	}
	var tuned time.Time
	for range 12 {
		if read().Duration == 100*time.Millisecond {
			tuned = time.Now()
			break
		}
	}
	if tuned.IsZero() {
		t.Fatal("target_fps did not take effect")
	}
	for range 6 {
		if got := read().Duration; got != 100*time.Millisecond {
			t.Fatalf("unstable frame duration %s", got)
		}
	}
	elapsed := time.Since(tuned)
	if elapsed < 450*time.Millisecond {
		t.Fatalf("six 10 fps intervals took only %s", elapsed)
	}
	t.Logf("six 10 fps intervals took %s", elapsed)
	requested := time.Now()
	if err := sess.RequestKeyframe(); err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= 12; n++ {
		if read().KeyFrame {
			t.Logf("recovery IDR after %v (%d frames)", time.Since(requested), n)
			return
		}
	}
	t.Fatal("keyframe request did not produce an IDR within twelve frames")
}
