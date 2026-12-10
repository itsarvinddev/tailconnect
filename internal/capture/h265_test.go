package capture

import (
	"bytes"
	"io"
	"testing"
	"time"
)

func makeHEVCNAL(nalType byte, payload ...byte) []byte {
	hdr0 := (nalType & 0x3F) << 1
	hdr1 := byte(0x01)
	out := make([]byte, 0, 4+2+len(payload))
	out = append(out, 0x00, 0x00, 0x00, 0x01, hdr0, hdr1)
	out = append(out, payload...)
	return out
}

func TestH265ReaderDemuxesAndPrependsParameterSets(t *testing.T) {
	var stream bytes.Buffer
	// Frame 1: AUD + VPS(32) + SPS(33) + PPS(34) + IDR_W_RADL(19)
	stream.Write(makeHEVCNAL(35, 0x10))
	stream.Write(makeHEVCNAL(32, 0xAA, 0xBB))
	stream.Write(makeHEVCNAL(33, 0xCC, 0xDD))
	stream.Write(makeHEVCNAL(34, 0xEE, 0xFF))
	stream.Write(makeHEVCNAL(19, 0x80, 0x11, 0x22))
	// Frame 2: TRAIL_R(1) P-frame (first_slice_segment_in_pic_flag = 1 -> 0x80)
	stream.Write(makeHEVCNAL(1, 0x80, 0x33, 0x44))
	// Frame 3: IDR_N_LP(20) without inline VPS/SPS/PPS -> reader must prepend cached parameter sets
	stream.Write(makeHEVCNAL(20, 0x80, 0x55, 0x66))

	r := NewH265Reader(&stream)
	dur := 16 * time.Millisecond

	f1, err := r.NextFrame("display-0", dur)
	if err != nil {
		t.Fatalf("frame 1 error: %v", err)
	}
	if !f1.KeyFrame || f1.Codec != "h265" {
		t.Fatalf("expected keyframe h265, got key=%v codec=%q", f1.KeyFrame, f1.Codec)
	}

	f2, err := r.NextFrame("display-0", dur)
	if err != nil {
		t.Fatalf("frame 2 error: %v", err)
	}
	if f2.KeyFrame || f2.Codec != "h265" {
		t.Fatalf("expected non-keyframe h265, got key=%v codec=%q", f2.KeyFrame, f2.Codec)
	}

	f3, err := r.NextFrame("display-0", dur)
	if err != nil {
		t.Fatalf("frame 3 error: %v", err)
	}
	if !f3.KeyFrame {
		t.Fatalf("expected frame 3 to be keyframe")
	}
	// Verify cached VPS(32), SPS(33), PPS(34) were prepended before IDR_N_LP(20).
	wantVPS := []byte{0x00, 0x00, 0x00, 0x01, 32 << 1, 0x01, 0xAA, 0xBB}
	wantSPS := []byte{0x00, 0x00, 0x00, 0x01, 33 << 1, 0x01, 0xCC, 0xDD}
	wantPPS := []byte{0x00, 0x00, 0x00, 0x01, 34 << 1, 0x01, 0xEE, 0xFF}
	if !bytes.Contains(f3.Data, wantVPS) || !bytes.Contains(f3.Data, wantSPS) || !bytes.Contains(f3.Data, wantPPS) {
		t.Fatalf("frame 3 missing prepended VPS/SPS/PPS: %x", f3.Data)
	}

	if _, err := r.NextFrame("display-0", dur); err != io.EOF {
		t.Fatalf("expected io.EOF after 3 frames, got %v", err)
	}
}
