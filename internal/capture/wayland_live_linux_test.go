//go:build linux

package capture

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/pion/rtp/codecs"
)

// Only scripts/check-wayland.sh supplies a private D-Bus and a disposable
// compositor. Verify the actual service process before opening any stream.
func TestWaylandIsolatedCapture(t *testing.T) {
	pid := os.Getenv("TAILASSIST_TEST_SCREENCAST_PID")
	if pid == "" {
		t.Skip("run scripts/check-wayland.sh for isolated Wayland capture")
	}
	dest, display := mutterScreenDest, "wayland-tailassist"
	if os.Getenv("TEST_BACKEND") == "portal" {
		dest, display = portalDest, "wayland-1"
	}
	if os.Getenv("WAYLAND_DISPLAY") != display || os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" || os.Getenv("DISPLAY") != "" ||
		!strings.HasPrefix(os.Getenv("HOME"), "/tmp/tailassist-wayland.") || os.Getenv("XDG_RUNTIME_DIR") != os.Getenv("HOME")+"/run" {
		t.Fatal("isolated display required")
	}
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var owner uint32
	if err := conn.BusObject().Call("org.freedesktop.DBus.GetConnectionUnixProcessID", 0, dest).Store(&owner); err != nil || strconv.Itoa(int(owner)) != pid {
		t.Fatalf("unexpected screen capture service %s, %v", dest, err)
	}
	if dest == mutterScreenDest {
		displays, err := listMutterDisplays(t.Context())
		if err != nil || len(displays) != 1 || displays[0].Width != 1280 || displays[0].Height != 720 {
			t.Fatalf("expected one private 1280x720 display, %v", err)
		}
	}
	_, dynamic := waylandPyGstReady()
	if dynamic == (os.Getenv("TEST_NO_PYTHON") == "1") {
		t.Fatal("unexpected Python GStreamer availability, use --no-python for the standalone pipeline")
	}
	enc, _ := waylandH264GstEncoder()
	t.Logf("%s, H.264 encoder=%s, GL plugins=%v, Python=%v", dest, enc, waylandGLReady(), dynamic)
	codecs := []string{"vp8", "h264"}
	if dynamic {
		codecs = append(codecs, "h265")
	}
	for _, codec := range codecs {
		t.Run(codec, func(t *testing.T) { captureWaylandStream(t, codec, dynamic, true) })
	}
}

// Explicit opt-in only. Capture the primary GNOME desktop in memory, without
// X11, an audio source, a viewer, a saved portal grant or a recording.
func TestWaylandLiveDesktop(t *testing.T) {
	if os.Getenv("TAILASSIST_TEST_LIVE_WAYLAND") != "1" {
		t.Skip("set TAILASSIST_TEST_LIVE_WAYLAND=1 to capture the current GNOME desktop")
	}
	if os.Getenv("XDG_SESSION_TYPE") != "wayland" || os.Getenv("WAYLAND_DISPLAY") == "" || os.Getenv("DISPLAY") != "" {
		t.Fatal("run inside the Wayland session with DISPLAY unset")
	}
	if displays, err := listMutterDisplays(t.Context()); err != nil || len(displays) == 0 {
		t.Fatalf("no active GNOME output: %v", err)
	}
	t.Setenv("TAILASSIST_WAYLAND_TOKEN_PATH", t.TempDir()+"/token")
	_, dynamic := waylandPyGstReady()
	for _, codec := range []string{"vp8", "h264", "h265"} {
		t.Run(codec, func(t *testing.T) { captureWaylandStream(t, codec, dynamic, false) })
	}
}

func captureWaylandStream(t *testing.T, codec string, dynamic, movingPattern bool) {
	c := NewPlatformCapturer().(*LinuxCapturer)
	t.Cleanup(func() {
		if c.IsRunning() {
			_ = c.Stop()
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	frames := make(chan VideoFrame, 4)
	err := c.Start(ctx, CaptureOptions{
		TargetFPS: 30, MaxWidth: 640, MaxHeight: 360, BitrateKbps: 2500, Codec: codec,
		OnVideoFrame: func(f VideoFrame) {
			select {
			case frames <- f:
			case <-ctx.Done():
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	done := c.done
	mutter := c.portal != nil && c.portal.isMutter
	c.mu.Unlock()
	if !movingPattern && !mutter {
		t.Fatal("expected direct Mutter capture")
	}
	const count, tuneAt, requestAt = 48, 7, 33
	var encoded [count][]byte
	keyIndex := -1
	var request, first time.Time
	var recovered time.Duration
	var keys []int
	for i := range count {
		var f VideoFrame
		select {
		case <-ctx.Done():
			t.Fatalf("timeout after %d frames", i)
		case <-done:
			t.Fatalf("capture stopped after %d frames", i)
		case f = <-frames:
		}
		if f.Codec != codec || (i == 0 && !f.KeyFrame) || len(f.Data) == 0 || f.Duration <= 0 {
			t.Fatalf("invalid frame %d, codec=%s key=%t bytes=%d duration=%s", i, f.Codec, f.KeyFrame, len(f.Data), f.Duration)
		}
		if f.KeyFrame {
			keys = append(keys, i)
			if !dynamic && i > 0 && keyIndex < 0 {
				keyIndex = i // gst-launch has no control pipe, wait for the next natural keyframe.
			} else if !request.IsZero() && recovered == 0 {
				recovered = time.Since(request)
				keyIndex = i
			}
		}
		encoded[i] = f.Data
		if i == tuneAt {
			first = time.Now()
			if dynamic {
				if err := c.Tune(15, 1400); err != nil {
					t.Fatal(err)
				}
			}
		}
		if dynamic && i == requestAt {
			request = time.Now()
			if err := c.RequestKeyframe(); err != nil {
				t.Fatal(err)
			}
		}
	}
	fps := (count - tuneAt - 1) / time.Since(first).Seconds()
	t.Logf("%d frames, %.1f fps, keys=%v", count, fps, keys)
	if dynamic {
		t.Logf("requested keyframe after frame %d, recovery=%s", requestAt, recovered)
		if fps < 12 || fps > 18 || keyIndex < 0 || keyIndex > requestAt+4 {
			t.Fatal("live pacing or keyframe request did not take effect")
		}
	} else if fps < 24 || fps > 36 || keyIndex < 0 {
		t.Fatal("standalone pacing or keyframe interval outside expected range")
	}
	cancel()
	if err := c.Stop(); err != nil || c.IsRunning() {
		t.Fatalf("failed to stop: %v", err)
	}
	checkWaylandDecode(t, codec, encoded[:], movingPattern)
	// A viewer waiting for recovery has no decoder state from the lost GOP.
	// The next keyframe must decode without any prefix, including parameter sets.
	checkWaylandDecode(t, codec, encoded[keyIndex:], movingPattern)
}

// FFmpeg can ingest H.264 and HEVC access units directly. VP8 packets need
// an IVF envelope. Disable output resampling when a live tune changes the rate.
func checkWaylandDecode(t *testing.T, codec string, frames [][]byte, movingPattern bool) {
	t.Helper()
	count := len(frames)
	var stream bytes.Buffer
	format := codec
	if codec == "h265" {
		format = "hevc"
	}
	if codec == "vp8" {
		format = "ivf"
		var hdr [ivfFileHeaderSize]byte
		copy(hdr[:], "DKIF")
		binary.LittleEndian.PutUint16(hdr[6:], ivfFileHeaderSize)
		copy(hdr[8:], "VP80")
		binary.LittleEndian.PutUint16(hdr[12:], 640)
		binary.LittleEndian.PutUint16(hdr[14:], 360)
		binary.LittleEndian.PutUint32(hdr[16:], 30)
		binary.LittleEndian.PutUint32(hdr[20:], 1)
		binary.LittleEndian.PutUint32(hdr[24:], uint32(count))
		stream.Write(hdr[:])
	}
	for i, data := range frames {
		if codec == "vp8" {
			var hdr [ivfFrameHeaderSize]byte
			binary.LittleEndian.PutUint32(hdr[:], uint32(len(data)))
			binary.LittleEndian.PutUint64(hdr[4:], uint64(i))
			stream.Write(hdr[:])
		}
		stream.Write(data)
	}
	if codec == "h264" {
		// Reparse the raw stdout fallback too. Multiple slices must remain
		// in one access unit, including after RTP fragmentation and reassembly.
		reader := NewH264Reader(bytes.NewReader(stream.Bytes()))
		var pay codecs.H264Payloader
		var depay codecs.H264Packet
		var received bytes.Buffer
		for i := range frames {
			f, err := reader.NextFrame("", time.Second/15)
			if err != nil {
				t.Fatalf("reading H.264 frame %d: %v", i, err)
			}
			for _, chunk := range pay.Payload(1128, f.Data) {
				data, err := depay.Unmarshal(chunk)
				if err != nil {
					t.Fatal(err)
				}
				received.Write(data)
			}
		}
		if _, err := reader.NextFrame("", 0); err != io.EOF {
			t.Fatalf("unexpected extra H.264 data: %v", err)
		}
		stream = received
	}
	decodeCtx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	cmd := exec.CommandContext(decodeCtx, "ffmpeg", "-v", "error", "-xerror", "-f", format, "-i", "pipe:0",
		"-fps_mode", "passthrough", "-f", "framehash", "pipe:1")
	cmd.Stdin = &stream
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("decode: %v: %.300s", err, out)
	}
	hashes := map[string]bool{}
	decoded := 0
	for line := range strings.Lines(string(out)) {
		if strings.HasPrefix(line, "0,") {
			decoded++
			hashes[line[strings.LastIndex(line, ",")+1:]] = true
		}
	}
	if decoded != count {
		t.Fatalf("decoded %d of %d frames", decoded, count)
	}
	if movingPattern && (len(hashes) < count/2 || !bytes.Contains(out, []byte("640x360"))) {
		t.Fatalf("decoded %d frames (%d distinct), expected %d moving 640x360 frames: %.300s", decoded, len(hashes), count, out)
	}
}
