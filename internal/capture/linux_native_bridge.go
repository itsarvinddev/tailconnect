//go:build linux

package capture

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The native Linux helper (apps/desktop/build/linux/TailAssistLinuxCapture.c)
// reads the PipeWire stream itself, converts and scales on the GPU with
// VA-API and encodes with h264_vaapi/hevc_vaapi. It speaks the TAWF frame
// protocol and JSON control lines of the Windows helper, so the session type
// in windows_native_bridge.go drives it.
const (
	linuxNativeHelperName = "tailassist-linux-capture"
	linuxNativeHelperEnv  = "TAILASSIST_LINUX_CAPTURE_BIN"
	// linuxNativeLogEnv set to 1 passes --verbose and the helper's stderr
	// (negotiated format, DMA-BUF or SHM, per-5s latency stats) to ours.
	linuxNativeLogEnv = "TAILASSIST_LINUX_CAPTURE_LOG"

	linuxNativeFirstFrameTimeout = 5 * time.Second
	linuxNativeProbeTimeout      = 8 * time.Second

	// linuxNativeExitNoEncoder is the helper's exit code when no VA-API
	// device can open the encoder (for example NVIDIA without VA-API encode).
	linuxNativeExitNoEncoder = 3
)

// linuxNativeCaptureSpec describes one helper capture session.
type linuxNativeCaptureSpec struct {
	NodeID      uint32
	PipeWireFD  int // descriptor number in the child; negative uses the default PipeWire daemon
	FPS         int
	BitrateKbps int
	MaxWidth    int
	MaxHeight   int
	Codec       string // "h264", "h265", or "av1"
	Chroma444   bool
	KeepaliveMs int
	// SourceWidth/SourceHeight/SourceMaxFPS pin the negotiated stream size and
	// rate; GNOME creates virtual monitors from them.
	SourceWidth  int
	SourceHeight int
	SourceMaxFPS string // fraction such as "60/1"
	Verbose      bool
}

func buildLinuxNativeCaptureArgs(spec linuxNativeCaptureSpec) []string {
	fps := spec.FPS
	if fps <= 0 {
		fps = 60
	}
	fps = min(fps, 120)
	bitrate := spec.BitrateKbps
	if bitrate <= 0 {
		bitrate = 6000
	}
	codec := "h264"
	switch normalizeCaptureCodec(spec.Codec) {
	case "h265":
		codec = "h265"
	case "av1":
		codec = "av1"
	}
	args := []string{
		"--node", strconv.FormatUint(uint64(spec.NodeID), 10),
		"--fps", strconv.Itoa(fps),
		"--bitrate", strconv.Itoa(bitrate),
		"--codec", codec,
		"--keepalive-ms", strconv.Itoa(max(spec.KeepaliveMs, 0)),
	}
	if spec.PipeWireFD >= 0 {
		args = append(args, "--pipewire-fd", strconv.Itoa(spec.PipeWireFD))
	}
	if spec.MaxWidth > 0 && spec.MaxHeight > 0 {
		args = append(args, "--max-width", strconv.Itoa(spec.MaxWidth), "--max-height", strconv.Itoa(spec.MaxHeight))
	}
	if spec.SourceWidth > 0 && spec.SourceHeight > 0 {
		args = append(args, "--source-size", fmt.Sprintf("%dx%d", spec.SourceWidth, spec.SourceHeight))
	}
	if spec.SourceMaxFPS != "" {
		args = append(args, "--source-max-fps", spec.SourceMaxFPS)
	}
	if spec.Verbose {
		args = append(args, "--verbose")
	}
	if spec.Chroma444 {
		args = append(args, "--chroma444")
	}
	return args
}

// linuxNativeHelperPath returns the helper to run, or "" when there is none.
// TAILASSIST_LINUX_CAPTURE_BIN names it explicitly ("0" or "off" disables
// it); otherwise it must sit next to the running executable.
func linuxNativeHelperPath() string {
	return resolveLinuxNativeHelper(os.Getenv(linuxNativeHelperEnv), os.Executable)
}

func resolveLinuxNativeHelper(env string, executable func() (string, error)) string {
	env = strings.TrimSpace(env)
	switch strings.ToLower(env) {
	case "0", "off", "false", "no", "disabled":
		return ""
	case "":
	default:
		if isExecutableFile(env) {
			return env
		}
		return ""
	}
	exe, err := executable()
	if err != nil || exe == "" {
		return ""
	}
	dirs := []string{filepath.Dir(exe)}
	if resolved, rErr := filepath.EvalSymlinks(exe); rErr == nil && filepath.Dir(resolved) != dirs[0] {
		dirs = append(dirs, filepath.Dir(resolved))
	}
	for _, dir := range dirs {
		if p := filepath.Join(dir, linuxNativeHelperName); isExecutableFile(p) {
			return p
		}
	}
	return ""
}

func isExecutableFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0
}

// linuxNativeProbe is the helper's --probe answer.
type linuxNativeProbe struct {
	H264     bool   `json:"h264"`
	H265     bool   `json:"h265"`
	AV1      bool   `json:"av1,omitempty"`
	NVENC    bool   `json:"nvenc,omitempty"`
	H264High bool   `json:"h264_high,omitempty"`
	Device   string `json:"device"`
	Driver   string `json:"driver"`
}

func (p linuxNativeProbe) supports(codec string) bool {
	switch normalizeCaptureCodec(codec) {
	case "h264":
		return p.H264
	case "h265":
		return p.H265
	case "av1":
		return p.AV1
	}
	return false
}

func parseLinuxNativeProbe(out []byte) (linuxNativeProbe, error) {
	var p linuxNativeProbe
	line := bytes.TrimSpace(out)
	if i := bytes.LastIndexByte(line, '\n'); i >= 0 {
		line = line[i+1:]
	}
	if err := json.Unmarshal(line, &p); err != nil {
		return linuxNativeProbe{}, fmt.Errorf("native capture probe: %w", err)
	}
	return p, nil
}

var (
	linuxNativeMu       sync.Mutex
	linuxNativeProbed   bool
	linuxNativeProbeFor string
	linuxNativeProbeRes linuxNativeProbe
	linuxNativeDisabled bool // the helper failed in a way a retry cannot fix
)

// linuxNativeHelper returns the helper path and its probe when the helper
// exists and its VA-API device can encode at least one codec. The probe runs
// once per helper path for the life of the process.
func linuxNativeHelper(ctx context.Context) (string, linuxNativeProbe, bool) {
	path := linuxNativeHelperPath()
	if path == "" {
		return "", linuxNativeProbe{}, false
	}
	linuxNativeMu.Lock()
	defer linuxNativeMu.Unlock()
	if linuxNativeDisabled && linuxNativeProbeFor == path {
		return "", linuxNativeProbe{}, false
	}
	if !linuxNativeProbed || linuxNativeProbeFor != path {
		linuxNativeProbed = true
		linuxNativeProbeFor = path
		linuxNativeDisabled = false
		linuxNativeProbeRes = linuxNativeProbe{}
		pctx, cancel := context.WithTimeout(ctx, linuxNativeProbeTimeout)
		out, err := exec.CommandContext(pctx, path, "--probe").Output()
		cancel()
		// Exit 3 still prints a valid answer: no codec available.
		if p, pErr := parseLinuxNativeProbe(out); pErr == nil {
			linuxNativeProbeRes = p
		} else if err == nil {
			linuxNativeProbeRes = linuxNativeProbe{}
		}
	}
	p := linuxNativeProbeRes
	return path, p, p.H264 || p.H265
}

func disableLinuxNativeHelper(path string) {
	linuxNativeMu.Lock()
	if linuxNativeProbeFor == path {
		linuxNativeDisabled = true
	}
	linuxNativeMu.Unlock()
}

// tailBuffer keeps the last bytes written, for error messages.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
	tee io.Writer
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.max; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
	}
	t.mu.Unlock()
	if t.tee != nil {
		_, _ = t.tee.Write(p)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.buf))
}

// linuxNativeSession is a running helper that has produced its first frame.
type linuxNativeSession struct {
	*winNativeBridgeSession
	stderr *tailBuffer
}

// linuxNativeControl extends the Windows control command with live
// resolution bounds, which only the Linux helper understands.
type linuxNativeControl struct {
	Kind        string `json:"kind"`
	BitrateKbps int    `json:"bitrate_kbps,omitempty"`
	TargetFPS   int    `json:"target_fps,omitempty"`
	MaxWidth    int    `json:"max_width,omitempty"`
	MaxHeight   int    `json:"max_height,omitempty"`
}

func (s *linuxNativeSession) TuneWithResolution(bitrateKbps, targetFPS, maxWidth, maxHeight int) error {
	raw, err := json.Marshal(linuxNativeControl{
		Kind:        "tune",
		BitrateKbps: bitrateKbps,
		TargetFPS:   targetFPS,
		MaxWidth:    maxWidth,
		MaxHeight:   maxHeight,
	})
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	s.stdinMu.Lock()
	defer s.stdinMu.Unlock()
	if s.stdin == nil {
		return errors.New("native capture control pipe closed")
	}
	_, err = s.stdin.Write(raw)
	return err
}

// Kill stops the helper's whole process group without waiting for "stop".
func (s *linuxNativeSession) Kill() {
	if s == nil || s.cmd == nil || s.cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGKILL)
}

// startLinuxNativeSession runs the helper and waits for its first encoded
// frame. pwFile, when set, is inherited as descriptor 3 (spec.PipeWireFD must
// then be 3). On any failure the helper is gone when this returns, and the
// caller's pwFile stays open for a fallback pipeline.
func startLinuxNativeSession(runCtx context.Context, helper string, spec linuxNativeCaptureSpec, pwFile *os.File, displayID string, timeout time.Duration) (*linuxNativeSession, VideoFrame, error) {
	verbose := strings.TrimSpace(os.Getenv(linuxNativeLogEnv)) == "1"
	spec.Verbose = spec.Verbose || verbose
	tail := &tailBuffer{max: 4096}
	if verbose {
		tail.tee = os.Stderr
	}
	sess, err := startWinNativeBridgeSession(runCtx, helper, buildLinuxNativeCaptureArgs(spec), displayID, func(cmd *exec.Cmd) {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if pwFile != nil {
			cmd.ExtraFiles = []*os.File{pwFile}
		}
		cmd.Stderr = tail
	})
	if err != nil {
		return nil, VideoFrame{}, fmt.Errorf("start native capture helper: %w", err)
	}
	s := &linuxNativeSession{winNativeBridgeSession: sess, stderr: tail}

	type result struct {
		frame VideoFrame
		err   error
	}
	first := make(chan result, 1)
	go func() {
		f, fErr := s.NextFrame()
		first <- result{f, fErr}
	}()
	var res result
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case res = <-first:
	case <-timer.C:
		res.err = fmt.Errorf("no frame within %s", timeout)
		s.Kill()
	case <-runCtx.Done():
		res.err = runCtx.Err()
		s.Kill()
	}
	if res.err == nil {
		return s, res.frame, nil
	}
	_ = s.Close()
	if code := s.cmd.ProcessState.ExitCode(); code == linuxNativeExitNoEncoder {
		disableLinuxNativeHelper(helper)
	}
	msg := res.err.Error()
	if errors.Is(res.err, io.EOF) || errors.Is(res.err, io.ErrUnexpectedEOF) {
		msg = "helper exited"
	}
	if detail := s.stderr.String(); detail != "" {
		msg += ": " + lastLines(detail, 3)
	}
	return nil, VideoFrame{}, errors.New("native capture: " + msg)
}

func lastLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
}
