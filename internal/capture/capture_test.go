package capture

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestIVFReaderDemuxesVP8KeyframesAndInterframes(t *testing.T) {
	var buf bytes.Buffer
	ivfHeader := make([]byte, ivfFileHeaderSize)
	copy(ivfHeader[0:4], "DKIF")
	copy(ivfHeader[8:12], "VP80")
	binary.LittleEndian.PutUint16(ivfHeader[12:14], 1280)
	binary.LittleEndian.PutUint16(ivfHeader[14:16], 720)
	binary.LittleEndian.PutUint32(ivfHeader[16:20], 30)
	binary.LittleEndian.PutUint32(ivfHeader[20:24], 1)
	buf.Write(ivfHeader)

	writeFrame := func(payload []byte, pts uint64) {
		var fh [ivfFrameHeaderSize]byte
		binary.LittleEndian.PutUint32(fh[0:4], uint32(len(payload)))
		binary.LittleEndian.PutUint64(fh[4:12], pts)
		buf.Write(fh[:])
		buf.Write(payload)
	}
	vp8Keyframe := []byte{0x10, 0x00, 0x00, 0x9d, 0x01, 0x2a}
	vp8Interframe := []byte{0x11, 0x22, 0x33}
	writeFrame(vp8Keyframe, 0)
	writeFrame(vp8Interframe, 1)

	ir, err := NewIVFReader(&buf)
	if err != nil {
		t.Fatalf("NewIVFReader failed: %v", err)
	}
	if ir.Header.FourCC != "VP80" || ir.Header.Width != 1280 || ir.Header.Height != 720 {
		t.Fatalf("unexpected IVF header: %+v", ir.Header)
	}

	f1, err := ir.NextFrame("display-0", 33*time.Millisecond)
	if err != nil {
		t.Fatalf("NextFrame #1 failed: %v", err)
	}
	if !f1.KeyFrame || f1.Codec != "vp8" || len(f1.Data) != 6 {
		t.Fatalf("unexpected keyframe: %+v", f1)
	}

	f2, err := ir.NextFrame("display-0", 33*time.Millisecond)
	if err != nil {
		t.Fatalf("NextFrame #2 failed: %v", err)
	}
	if f2.KeyFrame || len(f2.Data) != 3 {
		t.Fatalf("unexpected interframe: %+v", f2)
	}
}

func TestDisplayAndPipeWireExclusionParsers(t *testing.T) {
	xrandrOut := `Screen 0: minimum 320 x 200, current 4480 x 1440, maximum 16384 x 16384
DP-1 connected primary 2560x1440+0+0 (normal left inverted right x axis y axis) 597mm x 336mm
HDMI-1 connected 1920x1080+2560+0 (normal left inverted right x axis y axis) 476mm x 268mm
DP-2 disconnected (normal left inverted right x axis y axis)`

	displays := ParseXrandrOutput(xrandrOut)
	if len(displays) != 2 {
		t.Fatalf("expected 2 xrandr displays, got %d: %+v", len(displays), displays)
	}
	if !displays[0].Primary || displays[0].Width != 2560 || displays[0].X != 0 || displays[0].Y != 0 {
		t.Fatalf("unexpected primary xrandr display: %+v", displays[0])
	}
	if displays[1].Name != "HDMI-1" || displays[1].X != 2560 || displays[1].Y != 0 || displays[1].Width != 1920 {
		t.Fatalf("unexpected secondary xrandr display: %+v", displays[1])
	}
	if picked, ok := FindDisplayByID(displays, "display-1"); !ok || picked.Name != "HDMI-1" {
		t.Fatalf("FindDisplayByID(display-1) = %+v, %v", picked, ok)
	}
	if picked, ok := FindDisplayByID(displays, "nonexistent"); !ok || !picked.Primary {
		t.Fatalf("FindDisplayByID fallback = %+v, %v", picked, ok)
	}

	pwOut := `	id 42, type PipeWire:Interface:Node/3
		application.name = "TailConnect"
		application.process.id = "9876"
		media.class = "Stream/Output/Audio"
	id 43, type PipeWire:Interface:Node/3
		application.name = "Spotify"
		application.process.id = "1234"
		media.class = "Stream/Output/Audio"`

	nodes := ParsePipeWireNodes(pwOut)
	if len(nodes) != 2 {
		t.Fatalf("expected 2 PipeWire nodes, got %d", len(nodes))
	}
	excluded := FilterExcludedPipeWireNodeIDs(nodes, []int{9876})
	if len(excluded) != 1 || excluded[0] != "42" {
		t.Fatalf("expected TailConnect node 42 excluded, got %v", excluded)
	}

	darwinJSON := []byte(`{
	  "SPDisplaysDataType": [{
	    "spdisplays_ndrvs": [{
	      "_name": "Color LCD",
	      "_spdisplays_resolution": "3024 x 1964 Retina",
	      "_spdisplays_pixels": "3024 x 1964",
	      "spdisplays_main": "spdisplays_yes"
	    }]
	  }]
	}`)
	macDisplays := ParseDarwinDisplaysJSON(darwinJSON)
	if len(macDisplays) != 1 || macDisplays[0].Scale != 2.0 || macDisplays[0].Width != 3024 {
		t.Fatalf("unexpected parsed macOS displays: %+v", macDisplays)
	}

	pids := NormalizedExcludedPIDs(AudioCaptureConfig{ExcludeSelfAudio: true, ExcludeProcessIDs: []int{os.Getpid(), 555}})
	if len(pids) != 2 || pids[0] != os.Getpid() || pids[1] != 555 {
		t.Fatalf("unexpected normalized excluded PIDs: %v", pids)
	}
}

func TestPlatformCapturerHeadlessVP8Stream(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed; skipping live VP8 capture test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cap := NewPlatformCapturer()
	displays, err := cap.ListDisplays(ctx)
	if err != nil || len(displays) == 0 {
		t.Fatalf("ListDisplays failed: displays=%+v err=%v", displays, err)
	}
	plan := cap.BuildAudioExclusion(ctx, AudioCaptureConfig{Enabled: true, ExcludeSelfAudio: true})
	if len(plan.ExcludedPIDs) == 0 || plan.ExcludedPIDs[0] != os.Getpid() {
		t.Fatalf("expected self PID in audio exclusion plan, got %+v", plan)
	}

	frames := make(chan VideoFrame, 8)
	if err := cap.Start(ctx, CaptureOptions{
		DisplayID:        displays[0].ID,
		TargetFPS:        15,
		BitrateKbps:      500,
		AllowTestPattern: true,
		OnVideoFrame: func(f VideoFrame) {
			select {
			case frames <- f:
			default:
			}
		},
	}); err != nil {
		t.Fatalf("Start headless capture failed: %v", err)
	}
	defer func() { _ = cap.Stop() }()

	select {
	case f := <-frames:
		if f.Codec != "vp8" || len(f.Data) == 0 {
			t.Fatalf("unexpected captured VP8 frame: %+v", f)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for live encoded VP8 frame")
	}
}
