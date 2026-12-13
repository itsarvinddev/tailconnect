package capture

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"testing/iotest"
	"time"
)

func TestAnnexBReturnsFrameAsSoonAsNextHeaderArrives(t *testing.T) {
	// A live encoder may pause here on a static desktop. A read past the
	// header would hold the previous frame until another frame or EOF.
	stalled := errors.New("read past next slice header")
	for _, tc := range []struct {
		codec string
		first []byte
		next  []byte
	}{
		{"h264", []byte{0, 0, 0, 1, 0x65, 0x80, 42}, []byte{0, 0, 1, 0x41, 0x80}},
		{"h265", makeHEVCNAL(19, 0x80, 42), makeHEVCNAL(1, 0x80)},
	} {
		t.Run(tc.codec, func(t *testing.T) {
			stream := io.MultiReader(bytes.NewReader(tc.first), iotest.OneByteReader(bytes.NewReader(tc.next)), iotest.ErrReader(stalled))
			r := newAnnexBFrameReader(stream, tc.codec)
			got, err := r.NextFrame("display", time.Second/60)
			if err != nil || !bytes.Equal(got.Data, tc.first) {
				t.Fatalf("first frame = %x, %v", got.Data, err)
			}
			if _, err := r.NextFrame("display", time.Second/60); !errors.Is(err, stalled) {
				t.Fatalf("next read lost encoder error: %v", err)
			}
		})
	}
}

func TestAnnexBAccessUnitLimitIncludesCachedHeaders(t *testing.T) {
	for _, codec := range []string{"h264", "h265"} {
		t.Run(codec, func(t *testing.T) {
			limit := h264MaxAccessUnitBytes
			set := []byte{0, 0, 0, 1, 0x67, 0x42}
			slice := []byte{0, 0, 0, 1, 0x65, 0x80}
			if codec == "h265" {
				limit = h265MaxAccessUnitBytes
				set, slice = makeHEVCNAL(32, 0x42), makeHEVCNAL(19, 0x80)
			}
			large := append(bytes.Clone(slice), bytes.Repeat([]byte{0xab}, limit-len(slice))...)
			// Allow a full-size frame even with the next start code buffered.
			r := newAnnexBFrameReader(io.MultiReader(bytes.NewReader(large), bytes.NewReader(slice)), codec)
			if got, err := r.NextFrame("", 0); err != nil || len(got.Data) != limit {
				t.Fatalf("frame at limit: size=%d, err=%v", len(got.Data), err)
			}
			r = newAnnexBFrameReader(io.MultiReader(bytes.NewReader(set), bytes.NewReader(slice), bytes.NewReader(large)), codec)
			if _, err := r.NextFrame("", 0); err != nil {
				t.Fatal(err)
			}
			if _, err := r.NextFrame("", 0); err == nil {
				t.Fatal("accepted oversized access unit after prepending cached headers")
			}
		})
	}
}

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
