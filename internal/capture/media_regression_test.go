package capture

import (
	"bytes"
	"io"
	"testing"
	"time"
)

func TestHEVCLargeKeyframeAndMultipleSlices(t *testing.T) {
	// Valid 4K IDRs can exceed H.264's 4 MiB NAL limit. HEVC's 8 MiB limit
	// must apply to the shared NAL scanner as well as the access-unit buffer.
	payload := bytes.Repeat([]byte{0x7f}, 5*1024*1024)
	payload[0] = 0x80
	first := makeHEVCNAL(19, payload...)
	secondSlice := makeHEVCNAL(19, 0x00, 0x44)
	next := makeHEVCNAL(1, 0x80, 0x55)
	stream := append(append(first, secondSlice...), next...)
	reader := NewH265Reader(bytes.NewReader(stream))
	frame, err := reader.NextFrame("display-0", time.Second/120)
	if err != nil {
		t.Fatal(err)
	}
	if !frame.KeyFrame || len(frame.Data) != len(first)+len(secondSlice) {
		t.Fatalf("multi-slice IDR was split: key=%v size=%d", frame.KeyFrame, len(frame.Data))
	}
	if _, err := reader.NextFrame("display-0", time.Second/120); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.NextFrame("display-0", time.Second/120); err != io.EOF {
		t.Fatalf("end = %v, want EOF", err)
	}
}

func TestCaptureBoundsNeverNormalizeToZero(t *testing.T) {
	for _, bounds := range [][2]int{{1, 1}, {3, 1}, {99999, 99999}} {
		w, h := (CaptureOptions{MaxWidth: bounds[0], MaxHeight: bounds[1]}).EffectiveMaxBounds()
		if w < 2 || h < 2 || w%2 != 0 || h%2 != 0 || w > 7680 || h > 4320 {
			t.Fatalf("invalid normalized bounds %dx%d from %v", w, h, bounds)
		}
	}
}
