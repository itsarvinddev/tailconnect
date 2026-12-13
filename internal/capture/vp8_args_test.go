package capture

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestVP8SoftwareKeyframeInterval(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	const fps = 12
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	args := appendVP8Output([]string{"-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=12", "-frames:v", "37"}, fps, 700, 8)
	out, err := exec.CommandContext(ctx, ffmpeg, args...).Output()
	if e, ok := err.(*exec.ExitError); ok {
		if strings.Contains(string(e.Stderr), "Unknown encoder") {
			t.Skip("libvpx unavailable")
		}
		t.Fatalf("ffmpeg: %s", e.Stderr)
	}
	if err != nil {
		t.Fatal(err)
	}
	ivf, err := NewIVFReader(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	count, lastKey := 0, -fps
	for {
		frame, err := ivf.NextFrame("test", time.Second/fps)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if frame.KeyFrame {
			lastKey = count
		}
		if count-lastKey >= fps {
			t.Fatalf("no recovery keyframe at frame %d, last at %d", count, lastKey)
		}
		count++
	}
	if count != 37 {
		t.Fatalf("received %d frames", count)
	}
}
