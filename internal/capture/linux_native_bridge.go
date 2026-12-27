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

	"github.com/itsarvinddev/tailconnect/internal/appname"
)

const (
	linuxNativeHelperName = "tailconnect-linux-capture"
	linuxNativeHelperEnv  = "TAILCONNECT_LINUX_CAPTURE_BIN"
	linuxNativeLogEnv     = "TAILCONNECT_LINUX_CAPTURE_LOG"

	linuxNativeFirstFrameTimeout = 5 * time.Second
	linuxNativeProbeTimeout      = 8 * time.Second

	linuxNativeExitNoEncoder = 3
)

type linuxNativeCaptureSpec struct {
	NodeID       uint32
	PipeWireFD   int
	FPS          int
	BitrateKbps  int
	MaxWidth     int
	MaxHeight    int
	Codec        string
	Chroma444    bool
	KeepaliveMs  int
	SourceWidth  int
	SourceHeight int
	SourceMaxFPS string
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
	} else if codec == "h264" {
		// The screen track is offered as constrained baseline, and Firefox's OpenH264 decoder cannot decode anything higher.
		args = append(args, "--baseline")
	}
	return args
}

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
		if p := appname.InstalledPath(dir, linuxNativeHelperName); isExecutableFile(p) {
			return p
		}
	}
	return ""
}

func isExecutableFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0
}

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

type linuxNativeProbeCache struct {
	mu                  sync.Mutex
	probed              bool
	probeFor            string
	probeRes            linuxNativeProbe
	probeFailure        string
	permanentlyDisabled bool
}

var linuxNativeCache linuxNativeProbeCache

func (c *linuxNativeProbeCache) probe(ctx context.Context, path string) (string, linuxNativeProbe, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.permanentlyDisabled && c.probeFor == path {
		return "", linuxNativeProbe{}, false
	}
	if !c.probed || c.probeFor != path {
		c.probed = true
		c.probeFor = path
		c.permanentlyDisabled = false
		c.probeRes = linuxNativeProbe{}
		c.probeFailure = ""
		pctx, cancel := context.WithTimeout(ctx, linuxNativeProbeTimeout)
		cmd := exec.CommandContext(pctx, path, "--probe")
		stderr := &tailBuffer{max: 2048}
		cmd.Stderr = stderr
		out, err := cmd.Output()
		cancel()
		if p, pErr := parseLinuxNativeProbe(out); pErr == nil {
			c.probeRes = p
		} else {
			c.probeFailure = linuxNativeProbeFailure(err, stderr.String())
		}
	}
	p := c.probeRes
	return path, p, p.H264 || p.H265
}

func (c *linuxNativeProbeCache) failure(path string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.probeFor != path {
		return ""
	}
	return c.probeFailure
}

func linuxNativeProbeFailure(runErr error, stderr string) string {
	if detail := lastLines(stderr, 1); detail != "" {
		return detail
	}
	if runErr != nil {
		return runErr.Error()
	}
	return "it printed no result"
}

func (c *linuxNativeProbeCache) disable(path string) {
	c.mu.Lock()
	if c.probeFor == path {
		c.permanentlyDisabled = true
	}
	c.mu.Unlock()
}

func (c *linuxNativeProbeCache) reset() {
	c.mu.Lock()
	c.probed = false
	c.probeFor = ""
	c.probeRes = linuxNativeProbe{}
	c.probeFailure = ""
	c.permanentlyDisabled = false
	c.mu.Unlock()
}

func linuxNativeHelper(ctx context.Context) (string, linuxNativeProbe, bool) {
	path := linuxNativeHelperPath()
	if path == "" {
		return "", linuxNativeProbe{}, false
	}
	return linuxNativeCache.probe(ctx, path)
}

func linuxNativeHelperFailure() string {
	path := linuxNativeHelperPath()
	if path == "" {
		return ""
	}
	return linuxNativeCache.failure(path)
}

func disableLinuxNativeHelper(path string) {
	linuxNativeCache.disable(path)
}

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

type linuxNativeSession struct {
	*winNativeBridgeSession
	stderr *tailBuffer
}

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

func (s *linuxNativeSession) Kill() {
	if s == nil || s.cmd == nil || s.cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGKILL)
}

func startLinuxNativeSession(runCtx context.Context, helper string, spec linuxNativeCaptureSpec, pwFile *os.File, displayID string, timeout time.Duration) (*linuxNativeSession, VideoFrame, error) {
	if pwFile != nil {
		spec.PipeWireFD = firstInheritedExtraFD
	} else {
		spec.PipeWireFD = -1
	}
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
