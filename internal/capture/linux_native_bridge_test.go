//go:build linux

package capture

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const fakeLinuxHelperEnv = "TAILCONNECT_FAKE_LINUX_HELPER"

func TestMain(m *testing.M) {
	if mode := os.Getenv(fakeLinuxHelperEnv); mode != "" {
		os.Exit(runFakeLinuxHelper(mode))
	}
	os.Exit(m.Run())
}

func runFakeLinuxHelper(mode string) int {
	logPath := os.Getenv("TAILCONNECT_FAKE_LINUX_HELPER_LOG")
	logf := func(format string, args ...any) {
		if logPath == "" {
			return
		}
		f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return
		}
		fmt.Fprintf(f, format+"\n", args...)
		_ = f.Close()
	}
	args := os.Args[1:]
	logf("args %s", strings.Join(args, " "))
	if slices.Contains(args, "--probe") {
		switch mode {
		case "noencoder":
			fmt.Println(`libva info: noise on stdout`)
			fmt.Println(`{"h264":false,"h265":false,"device":"","driver":""}`)
			return linuxNativeExitNoEncoder
		default:
			fmt.Println(`{"h264":true,"h265":false,"device":"/dev/dri/renderD128","driver":"fake"}`)
			return 0
		}
	}
	if i := slices.Index(args, "--pipewire-fd"); i >= 0 && i+1 < len(args) && args[i+1] == "3" {
		if f := os.NewFile(3, "pw"); f != nil {
			_, err := f.WriteString("fd3-ok")
			logf("fd3 write err=%v", err)
			_ = f.Close()
		}
	}
	fmt.Fprintln(os.Stderr, "fake helper starting")
	switch mode {
	case "exit3":
		fmt.Fprintln(os.Stderr, "no VA-API device can open h264_vaapi")
		return linuxNativeExitNoEncoder
	case "exit5":
		fmt.Fprintln(os.Stderr, "stream error: no target node available")
		return 5
	case "hang":
		time.Sleep(time.Minute)
		return 0
	}
	frames := []VideoFrame{
		{Codec: "h264", KeyFrame: true, Data: []byte{0, 0, 0, 1, 0x67, 1, 0, 0, 0, 1, 0x68, 2, 0, 0, 0, 1, 0x65, 3}, Duration: 16667 * time.Microsecond, EncodeLatency: 4300 * time.Microsecond},
		{Codec: "h264", Data: []byte{0, 0, 0, 1, 0x41, 4}, Duration: 16667 * time.Microsecond, EncodeLatency: 2 * time.Millisecond},
	}
	w := bufio.NewWriter(os.Stdout)
	for _, f := range frames {
		if err := encodeWinNativeFrame(w, f); err != nil {
			return 6
		}
	}
	_ = w.Flush()
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		line := sc.Text()
		logf("ctl %s", line)
		if strings.Contains(line, `"keyframe"`) {
			_ = encodeWinNativeFrame(os.Stdout, VideoFrame{Codec: "h264", KeyFrame: true, Data: []byte{0, 0, 0, 1, 0x65, 9}, EncodeLatency: time.Millisecond})
		}
		if strings.Contains(line, `"stop"`) {
			return 0
		}
	}
	return 0
}

func fakeHelperEnv(t *testing.T, mode string) string {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), "helper.log")
	t.Setenv(fakeLinuxHelperEnv, mode)
	t.Setenv("TAILCONNECT_FAKE_LINUX_HELPER_LOG", logPath)
	return logPath
}

func readFakeLog(t *testing.T, path string) string {
	t.Helper()
	raw, _ := os.ReadFile(path)
	return string(raw)
}

func resetLinuxNativeProbe() {
	linuxNativeCache.reset()
}

func TestBuildLinuxNativeCaptureArgs(t *testing.T) {
	got := buildLinuxNativeCaptureArgs(linuxNativeCaptureSpec{
		NodeID: 77, PipeWireFD: 3, FPS: 144, BitrateKbps: 9000, MaxWidth: 1920, MaxHeight: 1080,
		Codec: "h265", KeepaliveMs: 16,
	})
	want := []string{"--node", "77", "--fps", "120", "--bitrate", "9000", "--codec", "h265", "--keepalive-ms", "16",
		"--pipewire-fd", "3", "--max-width", "1920", "--max-height", "1080"}
	if !slices.Equal(got, want) {
		t.Fatalf("args = %q, want %q", got, want)
	}

	got = buildLinuxNativeCaptureArgs(linuxNativeCaptureSpec{NodeID: 5, PipeWireFD: -1, Codec: "auto", KeepaliveMs: -1,
		SourceWidth: 2560, SourceHeight: 1440, SourceMaxFPS: "60/1", Verbose: true})
	want = []string{"--node", "5", "--fps", "60", "--bitrate", "6000", "--codec", "h264", "--keepalive-ms", "0",
		"--source-size", "2560x1440", "--source-max-fps", "60/1", "--verbose", "--baseline"}
	if !slices.Equal(got, want) {
		t.Fatalf("args = %q, want %q", got, want)
	}

	got = buildLinuxNativeCaptureArgs(linuxNativeCaptureSpec{NodeID: 5, PipeWireFD: -1, Codec: "h264", Chroma444: true})
	if slices.Contains(got, "--baseline") || !slices.Contains(got, "--chroma444") {
		t.Fatalf("4:4:4 capture cannot use the baseline profile: %q", got)
	}
}

func TestResolveLinuxNativeHelper(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "tailconnect-agent")
	helper := filepath.Join(dir, linuxNativeHelperName)
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	executable := func() (string, error) { return exe, nil }

	if got := resolveLinuxNativeHelper("", executable); got != "" {
		t.Fatalf("missing helper resolved to %q", got)
	}
	if err := os.WriteFile(helper, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := resolveLinuxNativeHelper("", executable); got != "" {
		t.Fatalf("non-executable helper resolved to %q", got)
	}
	if err := os.Chmod(helper, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := resolveLinuxNativeHelper("", executable); got != helper {
		t.Fatalf("helper next to executable = %q, want %q", got, helper)
	}
	for _, off := range []string{"0", "off", "Disabled"} {
		if got := resolveLinuxNativeHelper(off, executable); got != "" {
			t.Fatalf("env %q resolved to %q", off, got)
		}
	}
	if got := resolveLinuxNativeHelper(filepath.Join(dir, "nope"), executable); got != "" {
		t.Fatalf("missing env helper resolved to %q", got)
	}
	if got := resolveLinuxNativeHelper(exe, executable); got != exe {
		t.Fatalf("env helper = %q", got)
	}

	linkDir := t.TempDir()
	link := filepath.Join(linkDir, "tailconnect-agent")
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}
	if got := resolveLinuxNativeHelper("", func() (string, error) { return link, nil }); got != helper {
		t.Fatalf("helper via symlinked executable = %q, want %q", got, helper)
	}
}

func TestParseLinuxNativeProbe(t *testing.T) {
	p, err := parseLinuxNativeProbe([]byte("libva info: x\n{\"h264\":true,\"h265\":false,\"device\":\"/dev/dri/renderD129\",\"driver\":\"iHD\"}\n"))
	if err != nil || !p.H264 || p.H265 || p.Device != "/dev/dri/renderD129" {
		t.Fatalf("probe = %+v, %v", p, err)
	}
	if p.supports("h265") || p.supports("vp8") || !p.supports("h264") {
		t.Fatalf("supports mismatch for %+v", p)
	}
	if _, err := parseLinuxNativeProbe([]byte("garbage")); err == nil {
		t.Fatal("garbage probe parsed")
	}
}

func TestLinuxNativeCodecAndCaps(t *testing.T) {
	for in, want := range map[string]string{"": "h264", "auto": "h264", "h264": "h264", "h265": "h265", "av1": "av1", "vp8": "", "h265_hdr": ""} {
		if got := linuxNativeCodec(in); got != want {
			t.Fatalf("linuxNativeCodec(%q) = %q, want %q", in, got, want)
		}
	}
	if got := waylandCapsMaxFramerate("video/x-raw(ANY),width=2560,height=1440,max-framerate=60000/1001"); got != "60000/1001" {
		t.Fatalf("max framerate = %q", got)
	}
	if got := waylandCapsMaxFramerate("video/x-raw,max-framerate=30/1,format=BGRx"); got != "30/1" {
		t.Fatalf("max framerate = %q", got)
	}
	if got := waylandCapsMaxFramerate(""); got != "" {
		t.Fatalf("max framerate = %q", got)
	}
}

func TestLinuxNativeHelperProbeCachedAndDisabled(t *testing.T) {
	fakeHelperEnv(t, "frames")
	t.Setenv(linuxNativeHelperEnv, os.Args[0])
	resetLinuxNativeProbe()
	t.Cleanup(resetLinuxNativeProbe)

	path, p, ok := linuxNativeHelper(t.Context())
	if !ok || path != os.Args[0] || !p.H264 || p.H265 {
		t.Fatalf("helper = %q %+v %v", path, p, ok)
	}
	disableLinuxNativeHelper(path)
	if _, _, ok := linuxNativeHelper(t.Context()); ok {
		t.Fatal("disabled helper still offered")
	}

	resetLinuxNativeProbe()
	t.Setenv(fakeLinuxHelperEnv, "noencoder")
	if _, p, ok := linuxNativeHelper(t.Context()); ok || p.H264 {
		t.Fatalf("helper without encoder offered: %+v", p)
	}

	resetLinuxNativeProbe()
	t.Setenv(linuxNativeHelperEnv, "off")
	if _, _, ok := linuxNativeHelper(t.Context()); ok {
		t.Fatal("helper offered while disabled by env")
	}
}

func TestLinuxNativeHelperReportsWhyItCouldNotStart(t *testing.T) {
	loaderError := "error while loading shared libraries: libavcodec.so.62: cannot open shared object file: No such file or directory"
	helper := filepath.Join(t.TempDir(), "tailconnect-linux-capture")
	script := "#!/bin/sh\necho noise >&2\necho '" + loaderError + "' >&2\nexit 127\n"
	if err := os.WriteFile(helper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(linuxNativeHelperEnv, helper)
	resetLinuxNativeProbe()
	t.Cleanup(resetLinuxNativeProbe)

	if got := linuxNativeHelperFailure(); got != "" {
		t.Fatalf("failure reported before the helper ran: %q", got)
	}
	if _, _, ok := linuxNativeHelper(t.Context()); ok {
		t.Fatal("helper that cannot load was offered")
	}
	if got := linuxNativeHelperFailure(); got != loaderError {
		t.Fatalf("helper failure = %q, want the loader error", got)
	}

	if got := linuxNativeProbeFailure(errors.New("exit status 3"), ""); got != "exit status 3" {
		t.Fatalf("silent helper failure = %q", got)
	}
	if got := linuxNativeProbeFailure(nil, " \n"); got != "it printed no result" {
		t.Fatalf("empty helper output = %q", got)
	}
}

func TestLinuxNativeSessionFramesAndControl(t *testing.T) {
	logPath := fakeHelperEnv(t, "frames")
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	spec := linuxNativeCaptureSpec{NodeID: 42, FPS: 60, BitrateKbps: 6000, Codec: "h264", KeepaliveMs: 16}
	sess, first, err := startLinuxNativeSession(t.Context(), os.Args[0], spec, pw, "display-0", 10*time.Second)
	_ = pw.Close()
	if err != nil {
		t.Fatal(err)
	}
	fd3, _ := io.ReadAll(pr)
	if string(fd3) != "fd3-ok" {
		t.Fatalf("helper fd 3 got %q", fd3)
	}
	if !first.KeyFrame || first.Codec != "h264" || first.EncodeLatency != 4300*time.Microsecond || first.DisplayID != "display-0" {
		t.Fatalf("first frame = %+v", first)
	}
	second, err := sess.NextFrame()
	if err != nil || second.KeyFrame || second.EncodeLatency != 2*time.Millisecond {
		t.Fatalf("second frame = %+v, %v", second, err)
	}
	if err := sess.RequestKeyframe(); err != nil {
		t.Fatal(err)
	}
	key, err := sess.NextFrame()
	if err != nil || !key.KeyFrame {
		t.Fatalf("requested keyframe = %+v, %v", key, err)
	}
	if err := sess.Tune(4000, 30); err != nil {
		t.Fatal(err)
	}
	if err := sess.TuneWithResolution(3000, 60, 1280, 720); err != nil {
		t.Fatal(err)
	}
	if err := sess.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	log := readFakeLog(t, logPath)
	for _, want := range []string{
		"args --node 42 --fps 60 --bitrate 6000 --codec h264 --keepalive-ms 16 --pipewire-fd 3",
		`ctl {"kind":"keyframe"}`,
		`ctl {"kind":"tune","bitrate_kbps":4000,"target_fps":30}`,
		`ctl {"kind":"tune","bitrate_kbps":3000,"target_fps":60,"max_width":1280,"max_height":720}`,
		`ctl {"kind":"stop"}`,
	} {
		if !strings.Contains(log, want) {
			t.Fatalf("helper log lacks %q:\n%s", want, log)
		}
	}
	if err := sess.TuneWithResolution(1, 1, 1, 1); err == nil {
		t.Fatal("tune after close succeeded")
	}
}

func TestLinuxNativeSessionFailures(t *testing.T) {
	t.Setenv(linuxNativeHelperEnv, os.Args[0])
	resetLinuxNativeProbe()
	t.Cleanup(resetLinuxNativeProbe)
	spec := linuxNativeCaptureSpec{NodeID: 1, PipeWireFD: -1, Codec: "h264"}

	fakeHelperEnv(t, "exit5")
	if _, _, ok := linuxNativeHelper(t.Context()); !ok {
		t.Fatal("fake helper probe failed")
	}
	_, _, err := startLinuxNativeSession(t.Context(), os.Args[0], spec, nil, "display-0", 10*time.Second)
	if err == nil || !strings.Contains(err.Error(), "no target node available") {
		t.Fatalf("exit 5 error = %v", err)
	}
	if _, _, ok := linuxNativeHelper(t.Context()); !ok {
		t.Fatal("a stream failure must not disable the helper")
	}

	t.Setenv(fakeLinuxHelperEnv, "exit3")
	_, _, err = startLinuxNativeSession(t.Context(), os.Args[0], spec, nil, "display-0", 10*time.Second)
	if err == nil || !strings.Contains(err.Error(), "no VA-API device") {
		t.Fatalf("exit 3 error = %v", err)
	}
	if _, _, ok := linuxNativeHelper(t.Context()); ok {
		t.Fatal("helper still offered after it found no encoder")
	}

	t.Setenv(fakeLinuxHelperEnv, "hang")
	start := time.Now()
	_, _, err = startLinuxNativeSession(t.Context(), os.Args[0], spec, nil, "display-0", 300*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "no frame within") {
		t.Fatalf("hang error = %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("hung helper was not killed promptly (%s)", time.Since(start))
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err = startLinuxNativeSession(ctx, os.Args[0], spec, nil, "display-0", time.Second)
	if err == nil {
		t.Fatal("cancelled start succeeded")
	}
}

func TestLinuxCapturerNativeControlWithoutSession(t *testing.T) {
	c := &LinuxCapturer{}
	if err := c.TuneWithResolution(60, 6000, 1280, 720); !errors.Is(err, ErrNotImplemented) {
		t.Fatalf("TuneWithResolution without helper = %v", err)
	}
	if err := c.Tune(60, 6000); !errors.Is(err, ErrNotImplemented) {
		t.Fatalf("Tune without pipeline = %v", err)
	}
	if err := c.RequestKeyframe(); err != nil {
		t.Fatalf("RequestKeyframe without pipeline = %v", err)
	}
}

func TestLinuxNativeNodeLive(t *testing.T) {
	nodeEnv := os.Getenv("TAILCONNECT_TEST_LINUX_NATIVE_NODE")
	helper := os.Getenv(linuxNativeHelperEnv)
	if nodeEnv == "" || helper == "" {
		t.Skip("set TAILCONNECT_TEST_LINUX_NATIVE_NODE and TAILCONNECT_LINUX_CAPTURE_BIN")
	}
	var node uint32
	if _, err := fmt.Sscan(nodeEnv, &node); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "pipewire-0")
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	pwFile, err := conn.File()
	_ = conn.Close()
	if err != nil {
		t.Fatal(err)
	}
	spec := linuxNativeCaptureSpec{NodeID: node, PipeWireFD: 3, FPS: 60, BitrateKbps: 8000, Codec: "h264", KeepaliveMs: 16}
	sess, first, err := startLinuxNativeSession(t.Context(), helper, spec, pwFile, "display-0", linuxNativeFirstFrameTimeout)
	_ = pwFile.Close()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		sess.Kill()
		_ = sess.Close()
	}()
	if !first.KeyFrame || first.EncodeLatency <= 0 {
		t.Fatalf("first frame key=%v latency=%s", first.KeyFrame, first.EncodeLatency)
	}
	var (
		payload bytes.Buffer
		keys    = 1
		n       = 1
		latSum  = first.EncodeLatency
	)
	payload.Write(first.Data)
	deadline := time.Now().Add(4 * time.Second)
	step := 0
	for time.Now().Before(deadline) {
		f, err := sess.NextFrame()
		if err != nil {
			t.Fatal(err)
		}
		n++
		latSum += f.EncodeLatency
		if f.KeyFrame {
			keys++
		}
		payload.Write(f.Data)
		switch {
		case step == 0 && n == 60:
			step++
			if err := sess.RequestKeyframe(); err != nil {
				t.Fatal(err)
			}
		case step == 1 && n == 120:
			step++
			if err := sess.TuneWithResolution(3000, 60, 1280, 720); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Logf("frames=%d keys=%d avg latency=%s bytes=%d", n, keys, latSum/time.Duration(n), payload.Len())
	if keys < 3 {
		t.Fatalf("want start, requested and resize keyframes, got %d", keys)
	}
	if ff, err := exec.LookPath("ffprobe"); err == nil {
		cmd := exec.CommandContext(t.Context(), ff, "-v", "error", "-f", "h264", "-i", "pipe:0", "-count_frames",
			"-show_entries", "stream=width,height,nb_read_frames", "-of", "compact")
		cmd.Stdin = bytes.NewReader(payload.Bytes())
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("ffprobe: %v %s", err, out)
		}
		t.Logf("ffprobe: %s", strings.TrimSpace(string(out)))
	}
}

func TestLinuxNativeLive(t *testing.T) {
	if os.Getenv("TAILCONNECT_TEST_LINUX_NATIVE_LIVE") != "1" || os.Getenv(linuxNativeHelperEnv) == "" || os.Getenv("WAYLAND_DISPLAY") == "" {
		t.Skip("set TAILCONNECT_TEST_LINUX_NATIVE_LIVE=1, TAILCONNECT_LINUX_CAPTURE_BIN and WAYLAND_DISPLAY")
	}
	resetLinuxNativeProbe()
	t.Cleanup(resetLinuxNativeProbe)
	codec := os.Getenv("TAILCONNECT_TEST_LINUX_NATIVE_CODEC")
	if codec == "" {
		codec = "h264"
	}
	var (
		mu     sync.Mutex
		frames []VideoFrame
	)
	c := &LinuxCapturer{showCursor: true}
	fresh := os.Getenv("TAILCONNECT_TEST_LINUX_NATIVE_FRESH") == "1"
	expectFallback := os.Getenv("TAILCONNECT_TEST_LINUX_NATIVE_EXPECT") == "fallback"
	control := func(name string, err error) {
		if err == nil {
			return
		}
		if expectFallback {
			t.Logf("%s (fallback): %v", name, err)
			return
		}
		t.Fatalf("%s: %v", name, err)
	}
	err := c.Start(t.Context(), CaptureOptions{
		DisplayID:          "display-0",
		TargetFPS:          60,
		BitrateKbps:        8000,
		Codec:              codec,
		RequireFreshFrames: fresh,
		OnVideoFrame: func(f VideoFrame) {
			mu.Lock()
			frames = append(frames, f)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Stop() }()
	c.stdinMu.Lock()
	native := c.native != nil
	c.stdinMu.Unlock()
	if native == expectFallback {
		t.Fatalf("native helper in use = %v, want %v", native, !expectFallback)
	}
	time.Sleep(2 * time.Second)
	control("RequestKeyframe", c.RequestKeyframe())
	time.Sleep(time.Second)
	control("Tune", c.Tune(60, 3000))
	time.Sleep(time.Second)
	control("TuneWithResolution", c.TuneWithResolution(60, 3000, 1280, 720))
	time.Sleep(3 * time.Second)
	if err := c.Stop(); err != nil {
		t.Fatal(err)
	}
	if c.IsRunning() {
		t.Fatal("still running after Stop")
	}

	mu.Lock()
	defer mu.Unlock()
	var (
		keys    int
		latSum  time.Duration
		latMax  time.Duration
		latN    int
		payload bytes.Buffer
	)
	for _, f := range frames {
		if f.KeyFrame {
			keys++
		}
		if f.EncodeLatency > 0 {
			latN++
			latSum += f.EncodeLatency
			latMax = max(latMax, f.EncodeLatency)
		}
		payload.Write(f.Data)
	}
	if len(frames) < 10 || keys < 1 || (!expectFallback && (keys < 2 || latN == 0)) || !frames[0].KeyFrame {
		t.Fatalf("frames=%d keys=%d with latency=%d first key=%v", len(frames), keys, latN, len(frames) > 0 && frames[0].KeyFrame)
	}
	t.Logf("frames=%d keys=%d bytes=%d latency avg=%s max=%s", len(frames), keys, payload.Len(), latSum/time.Duration(max(latN, 1)), latMax)
	if out := os.Getenv("TAILCONNECT_TEST_LINUX_NATIVE_OUT"); out != "" {
		if err := os.WriteFile(out, payload.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if ff, err := exec.LookPath("ffmpeg"); err == nil {
		format := "h264"
		if codec == "h265" {
			format = "hevc"
		}
		cmd := exec.CommandContext(t.Context(), ff, "-hide_banner", "-v", "error", "-f", format, "-i", "pipe:0", "-f", "null", "-")
		cmd.Stdin = bytes.NewReader(payload.Bytes())
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg decode: %v %s", err, out)
		}
	}
	raw, _ := json.Marshal(map[string]any{"frames": len(frames), "keys": keys})
	t.Log(string(raw))
}
