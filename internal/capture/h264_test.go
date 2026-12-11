package capture

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestH264ReaderAccessUnitsAndSPSPPSPrepend(t *testing.T) {
	var stream bytes.Buffer
	// AU 1: SPS (7) + PPS (8) + IDR (5, first_mb_in_slice=0 -> 0x88)
	stream.Write([]byte{0x00, 0x00, 0x00, 0x01, 0x67, 0x42, 0xe0, 0x1f})
	stream.Write([]byte{0x00, 0x00, 0x00, 0x01, 0x68, 0xce, 0x3c, 0x80})
	stream.Write([]byte{0x00, 0x00, 0x01, 0x65, 0x88, 0x84, 0x21})
	// AU 2: non-IDR P-frame (1, first_mb_in_slice=0 -> 0x9a)
	stream.Write([]byte{0x00, 0x00, 0x00, 0x01, 0x41, 0x9a, 0x22, 0x33})
	// AU 3: second IDR WITHOUT inline SPS/PPS -> reader must prepend cached SPS+PPS!
	stream.Write([]byte{0x00, 0x00, 0x00, 0x01, 0x65, 0x88, 0xaa, 0xbb})

	r := NewH264Reader(&stream)

	f1, err := r.NextFrame("display-0", 33*time.Millisecond)
	if err != nil {
		t.Fatalf("NextFrame #1 failed: %v", err)
	}
	if !f1.KeyFrame || f1.Codec != "h264" || !bytes.Contains(f1.Data, []byte{0x67, 0x42}) || !bytes.Contains(f1.Data, []byte{0x65, 0x88}) {
		t.Fatalf("unexpected AU #1: key=%v codec=%s len=%d", f1.KeyFrame, f1.Codec, len(f1.Data))
	}

	f2, err := r.NextFrame("display-0", 33*time.Millisecond)
	if err != nil {
		t.Fatalf("NextFrame #2 failed: %v", err)
	}
	if f2.KeyFrame || f2.Codec != "h264" || !bytes.Contains(f2.Data, []byte{0x41, 0x9a}) {
		t.Fatalf("unexpected AU #2: key=%v codec=%s len=%d", f2.KeyFrame, f2.Codec, len(f2.Data))
	}

	f3, err := r.NextFrame("display-0", 33*time.Millisecond)
	if err != nil {
		t.Fatalf("NextFrame #3 failed: %v", err)
	}
	if !f3.KeyFrame || !bytes.Contains(f3.Data, []byte{0x67, 0x42, 0xe0, 0x1f}) || !bytes.Contains(f3.Data, []byte{0x68, 0xce, 0x3c, 0x80}) {
		t.Fatalf("expected cached SPS+PPS prepended to bare IDR keyframe, got %x", f3.Data)
	}

	if _, err := r.NextFrame("display-0", 33*time.Millisecond); !errors.Is(err, io.EOF) {
		t.Fatalf("expected EOF after 3rd AU, got %v", err)
	}
}

func TestH264ReaderFinalizesBeforeUpdatingSPSPPSAndTracksSeparately(t *testing.T) {
	spsOld := []byte{0x67, 0x42, 0xe0, 0x1e}
	ppsOld := []byte{0x68, 0xce, 0x01, 0x02}
	spsNew := []byte{0x67, 0x42, 0xe0, 0x34}
	ppsNew := []byte{0x68, 0xce, 0x09, 0x0a}

	writeNAL := func(buf *bytes.Buffer, nal []byte) {
		buf.Write([]byte{0x00, 0x00, 0x00, 0x01})
		buf.Write(nal)
	}

	var stream bytes.Buffer
	// AU 1: old SPS + old PPS + IDR1
	writeNAL(&stream, spsOld)
	writeNAL(&stream, ppsOld)
	writeNAL(&stream, []byte{0x65, 0x88, 0x11})
	// AU 2: bare IDR2 (must get old SPS + old PPS even though AU 3 starts with spsNew)
	writeNAL(&stream, []byte{0x65, 0x88, 0x22})
	// AU 3: new SPS + new PPS + IDR3
	writeNAL(&stream, spsNew)
	writeNAL(&stream, ppsNew)
	writeNAL(&stream, []byte{0x65, 0x88, 0x33})
	// AU 4: IDR with inline SPS only -> must still prepend cached ppsNew
	writeNAL(&stream, spsNew)
	writeNAL(&stream, []byte{0x65, 0x88, 0x44})
	// AU 5: IDR with inline PPS only -> must still prepend cached spsNew
	writeNAL(&stream, ppsNew)
	writeNAL(&stream, []byte{0x65, 0x88, 0x55})

	r := NewH264Reader(&stream)

	f1, err := r.NextFrame("display-0", 16*time.Millisecond)
	if err != nil || !f1.KeyFrame {
		t.Fatalf("AU 1 failed: key=%v err=%v", f1.KeyFrame, err)
	}

	f2, err := r.NextFrame("display-0", 16*time.Millisecond)
	if err != nil {
		t.Fatalf("AU 2 failed: %v", err)
	}
	if !bytes.Contains(f2.Data, spsOld) || !bytes.Contains(f2.Data, ppsOld) {
		t.Fatalf("AU 2 missing old SPS/PPS: %x", f2.Data)
	}
	if bytes.Contains(f2.Data, spsNew) || bytes.Contains(f2.Data, ppsNew) {
		t.Fatalf("AU 2 was contaminated by next frame's SPS/PPS: %x", f2.Data)
	}

	f3, err := r.NextFrame("display-0", 16*time.Millisecond)
	if err != nil {
		t.Fatalf("AU 3 failed: %v", err)
	}
	if !bytes.Contains(f3.Data, spsNew) || !bytes.Contains(f3.Data, ppsNew) {
		t.Fatalf("AU 3 missing new SPS/PPS: %x", f3.Data)
	}

	f4, err := r.NextFrame("display-0", 16*time.Millisecond)
	if err != nil {
		t.Fatalf("AU 4 failed: %v", err)
	}
	if !bytes.Contains(f4.Data, spsNew) || !bytes.Contains(f4.Data, ppsNew) {
		t.Fatalf("AU 4 (inline SPS only) missing prepended PPS: %x", f4.Data)
	}

	f5, err := r.NextFrame("display-0", 16*time.Millisecond)
	if err != nil {
		t.Fatalf("AU 5 failed: %v", err)
	}
	if !bytes.Contains(f5.Data, spsNew) || !bytes.Contains(f5.Data, ppsNew) {
		t.Fatalf("AU 5 (inline PPS only) missing prepended SPS: %x", f5.Data)
	}
	if _, err := r.NextFrame("display-0", 16*time.Millisecond); !errors.Is(err, io.EOF) {
		t.Fatalf("expected EOF after AU 5, got %v", err)
	}
}

func TestH264VAAPIOrLibx264LiveSmoke(t *testing.T) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var args []string
	if _, statErr := os.Stat("/dev/dri/renderD128"); statErr == nil {
		args = []string{
			"-hide_banner", "-loglevel", "error",
			"-vaapi_device", "/dev/dri/renderD128",
			"-f", "lavfi", "-i", "smptebars=size=640x360:rate=15",
			"-frames:v", "6",
			"-vf", "format=nv12,hwupload",
			"-c:v", "h264_vaapi",
			"-profile:v", "constrained_baseline",
			"-b:v", "1200k",
			"-g", "15",
			"-f", "h264", "pipe:1",
		}
	} else {
		args = []string{
			"-hide_banner", "-loglevel", "error",
			"-f", "lavfi", "-i", "smptebars=size=640x360:rate=15",
			"-frames:v", "6",
			"-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency",
			"-profile:v", "baseline", "-pix_fmt", "yuv420p",
			"-b:v", "1200k", "-g", "15",
			"-f", "h264", "pipe:1",
		}
	}

	cmd := exec.CommandContext(ctx, ffmpegPath, args...)
	out, runErr := cmd.Output()
	if runErr != nil {
		t.Skipf("H.264 encoder unavailable in test environment: %v", runErr)
	}

	reader := NewH264Reader(bytes.NewReader(out))
	var count, keyframes int
	for {
		f, fErr := reader.NextFrame("display-0", 66*time.Millisecond)
		if errors.Is(fErr, io.EOF) {
			break
		}
		if fErr != nil {
			t.Fatalf("NextFrame failed: %v", fErr)
		}
		count++
		if f.KeyFrame {
			keyframes++
		}
	}
	if count < 4 || keyframes < 1 {
		t.Fatalf("expected >=4 H.264 access units with >=1 keyframe, got count=%d keyframes=%d", count, keyframes)
	}
}
