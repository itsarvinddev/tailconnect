package capture

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestWinNativeFrameEncodeDecodeAndBounds(t *testing.T) {
	var buf bytes.Buffer
	want := VideoFrame{
		DisplayID: "display-1",
		Codec:     "h265",
		Data:      []byte{0x00, 0x00, 0x00, 0x01, 0x26, 0x01, 0xAF},
		KeyFrame:  true,
		Duration:  16667 * time.Microsecond,

		EncodeLatency: 9300 * time.Microsecond,
	}
	if err := encodeWinNativeFrame(&buf, want); err != nil {
		t.Fatalf("encodeWinNativeFrame: %v", err)
	}
	got, err := decodeWinNativeFrame(&buf, "display-1")
	if err != nil {
		t.Fatalf("decodeWinNativeFrame: %v", err)
	}
	if got.Codec != "h265" || !got.KeyFrame || !bytes.Equal(got.Data, want.Data) {
		t.Fatalf("decoded frame mismatch: got %+v want %+v", got, want)
	}
	if got.EncodeLatency != want.EncodeLatency {
		t.Fatalf("encode latency = %v, want %v", got.EncodeLatency, want.EncodeLatency)
	}
	for d, units := range map[time.Duration]uint16{
		0: 0, -time.Second: 0, time.Microsecond: 1, 250 * time.Microsecond: 2, time.Minute: 0xFFFF,
	} {
		if got := winNativeLatencyUnits(d); got != units {
			t.Fatalf("winNativeLatencyUnits(%v) = %d, want %d", d, got, units)
		}
	}

	if _, err := decodeWinNativeFrame(bytes.NewReader(make([]byte, winNativeHeaderSize)), "display-0"); err == nil {
		t.Fatal("expected corrupt magic to fail")
	}

	badHdr := []byte{'T', 'A', 'W', 'F', winNativeCodecH264, 0, 0, 0, 0, 0, 0x41, 0x1B, 0x7F, 0xFF, 0xFF, 0xFF}
	if _, err := decodeWinNativeFrame(bytes.NewReader(badHdr), "display-0"); err == nil {
		t.Fatal("expected oversize payload header to fail")
	}
}

func TestBuildWinNativeCaptureArgsH264Profile(t *testing.T) {
	has := func(spec winNativeCaptureSpec) bool {
		for _, arg := range buildWinNativeCaptureArgs(spec) {
			if arg == "--baseline" {
				return true
			}
		}
		return false
	}
	if !has(winNativeCaptureSpec{Codec: "h264"}) || !has(winNativeCaptureSpec{}) {
		t.Fatal("H.264 capture must ask for the baseline profile")
	}
	if has(winNativeCaptureSpec{Codec: "h264", Chroma444: true}) {
		t.Fatal("4:4:4 capture cannot use the baseline profile")
	}
	for _, codec := range []string{"h265", "h265_hdr", "av1"} {
		if has(winNativeCaptureSpec{Codec: codec}) {
			t.Fatalf("%s capture must not ask for an H.264 profile", codec)
		}
	}
}

func TestBuildWinNativeCaptureArgs(t *testing.T) {
	args := buildWinNativeCaptureArgs(winNativeCaptureSpec{
		DisplayID:   "display-2",
		FPS:         120,
		BitrateKbps: 14000,
		MaxWidth:    2560,
		MaxHeight:   1440,
		Codec:       "h265",
		ShowCursor:  false,
	})
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--capture",
		"--display display-2",
		"--fps 120",
		"--bitrate 14000",
		"--codec h265",
		"--max-width 2560",
		"--max-height 1440",
		"--hide-cursor",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %q", want, joined)
		}
	}

	hdrArgs := buildWinNativeCaptureArgs(winNativeCaptureSpec{
		DisplayID:   "display-0",
		FPS:         60,
		BitrateKbps: 16000,
		Codec:       "h265_hdr",
		HDR:         true,
		ShowCursor:  true,
	})
	hdrJoined := strings.Join(hdrArgs, " ")
	for _, want := range []string{"--codec h265", "--hdr"} {
		if !strings.Contains(hdrJoined, want) {
			t.Fatalf("missing %q in %q", want, hdrJoined)
		}
	}
	if strings.Contains(hdrJoined, "--hide-cursor") {
		t.Fatalf("unexpected --hide-cursor in %q", hdrJoined)
	}

	var hdrBuf bytes.Buffer
	if err := encodeWinNativeFrame(&hdrBuf, VideoFrame{
		DisplayID: "display-0",
		Codec:     "h265_hdr",
		Data:      []byte{0x00, 0x00, 0x00, 0x01, 0x26, 0x01, 0xBE},
		KeyFrame:  true,
		Duration:  16667 * time.Microsecond,
	}); err != nil {
		t.Fatalf("encodeWinNativeFrame(h265_hdr): %v", err)
	}
	gotHDR, err := decodeWinNativeFrame(&hdrBuf, "display-0")
	if err != nil || gotHDR.Codec != "h265_hdr" || !gotHDR.KeyFrame {
		t.Fatalf("decoded HDR frame mismatch: got (%+v, %v)", gotHDR, err)
	}

	var av1Buf bytes.Buffer
	if err := encodeWinNativeFrame(&av1Buf, VideoFrame{
		DisplayID: "display-0",
		Codec:     "av1",
		Data:      []byte{0x12, 0x00, 0x0A, 0x0B},
		KeyFrame:  true,
		Chroma444: true,
		Duration:  16667 * time.Microsecond,
	}); err != nil {
		t.Fatalf("encodeWinNativeFrame(av1): %v", err)
	}
	gotAV1, err := decodeWinNativeFrame(&av1Buf, "display-0")
	if err != nil || gotAV1.Codec != "av1" || !gotAV1.KeyFrame || !gotAV1.Chroma444 {
		t.Fatalf("decoded AV1 4:4:4 frame mismatch: got (%+v, %v)", gotAV1, err)
	}
}

func TestWinNativeBridgeHelperProcess(t *testing.T) {
	if os.Getenv("TAILCONNECT_WIN_BRIDGE_HELPER") != "1" {
		return
	}
	_ = encodeWinNativeFrame(os.Stdout, VideoFrame{
		Codec:    "h264",
		Data:     []byte{0x00, 0x00, 0x00, 0x01, 0x65, 0x88, 0x01},
		KeyFrame: true,
		Duration: 16667 * time.Microsecond,
	})
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		var cmd winNativeControlCommand
		if err := json.Unmarshal(sc.Bytes(), &cmd); err != nil {
			continue
		}
		switch cmd.Kind {
		case "keyframe":
			_ = encodeWinNativeFrame(os.Stdout, VideoFrame{
				Codec:    "h264",
				Data:     []byte{0x00, 0x00, 0x00, 0x01, 0x65, 0x88, 0x02},
				KeyFrame: true,
				Duration: 16667 * time.Microsecond,
			})
		case "tune":
			_ = encodeWinNativeFrame(os.Stdout, VideoFrame{
				Codec:    "h264",
				Data:     []byte(fmt.Sprintf("\x00\x00\x00\x01\x41tune:%d:%d", cmd.BitrateKbps, cmd.TargetFPS)),
				KeyFrame: false,
				Duration: 16667 * time.Microsecond,
			})
		case "stop":
			os.Exit(0)
		}
	}
	os.Exit(0)
}

func TestWinNativeBridgeSessionLifecycleAndControl(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	sess, err := startWinNativeBridgeSession(
		ctx,
		exe,
		[]string{"-test.run=^TestWinNativeBridgeHelperProcess$"},
		"display-0",
		func(cmd *exec.Cmd) {
			cmd.Env = append(os.Environ(), "TAILCONNECT_WIN_BRIDGE_HELPER=1")
		},
	)
	if err != nil {
		t.Fatalf("startWinNativeBridgeSession: %v", err)
	}
	defer func() { _ = sess.Close() }()

	f1, err := sess.NextFrame()
	if err != nil || !f1.KeyFrame || f1.Codec != "h264" {
		t.Fatalf("first frame = (%+v, %v), want h264 keyframe", f1, err)
	}
	if err := sess.RequestKeyframe(); err != nil {
		t.Fatalf("RequestKeyframe: %v", err)
	}
	f2, err := sess.NextFrame()
	if err != nil || !f2.KeyFrame || f2.Data[len(f2.Data)-1] != 0x02 {
		t.Fatalf("keyframe response = (%+v, %v)", f2, err)
	}
	if err := sess.Tune(9000, 60); err != nil {
		t.Fatalf("Tune: %v", err)
	}
	f3, err := sess.NextFrame()
	if err != nil || !strings.Contains(string(f3.Data), "tune:9000:60") {
		t.Fatalf("tune frame = (%q, %v)", string(f3.Data), err)
	}
	if err := sess.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}
