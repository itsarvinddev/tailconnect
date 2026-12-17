package capture

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	winNativeHeaderSize   = 16
	maxWinNativeFrameSize = 8 * 1024 * 1024

	winNativeCodecH264 byte = 1
	winNativeCodecH265 byte = 2
	winNativeCodecAV1  byte = 3

	winNativeFlagKeyframe  byte = 1 << 0
	winNativeFlagHDR       byte = 1 << 1
	winNativeFlagChroma444 byte = 1 << 2
)

var winNativeFrameMagic = [4]byte{'T', 'A', 'W', 'F'}

// Header bytes 6-7 carry capture to encoder output in units of 100
// microseconds, saturating at about 6.5 seconds. A helper that predates the
// field leaves them zero, which reads as unknown.
const winNativeLatencyUnit = 100 * time.Microsecond

func winNativeLatencyUnits(d time.Duration) uint16 {
	if d <= 0 {
		return 0
	}
	return uint16(min(max(d/winNativeLatencyUnit, 1), 0xFFFF))
}

// winNativeCaptureSpec describes a capture session launched against the
// native Windows DXGI/MediaFoundation helper (`tailassist-win-capture.exe`).
type winNativeCaptureSpec struct {
	DisplayID   string
	FPS         int
	BitrateKbps int
	MaxWidth    int
	MaxHeight   int
	Codec       string // "h264", "h265", "h265_hdr", or "av1"
	HDR         bool
	Chroma444   bool
	ShowCursor  bool
}

func buildWinNativeCaptureArgs(spec winNativeCaptureSpec) []string {
	displayID := strings.TrimSpace(spec.DisplayID)
	if displayID == "" {
		displayID = "display-0"
	}
	fps := spec.FPS
	if fps <= 0 {
		fps = 60
	}
	bitrate := spec.BitrateKbps
	if bitrate <= 0 {
		bitrate = 6000
	}
	normCodec := normalizeCaptureCodec(spec.Codec)
	wantHDR := spec.HDR || normCodec == "h265_hdr"
	codec := "h264"
	if normCodec == "av1" {
		codec = "av1"
	} else if normCodec == "h265" || normCodec == "h265_hdr" || wantHDR {
		codec = "h265"
	}
	args := []string{
		"--capture",
		"--display", displayID,
		"--fps", strconv.Itoa(fps),
		"--bitrate", strconv.Itoa(bitrate),
		"--codec", codec,
	}
	if wantHDR {
		args = append(args, "--hdr")
	}
	if spec.Chroma444 {
		args = append(args, "--chroma444")
	}
	if spec.MaxWidth > 0 && spec.MaxHeight > 0 {
		args = append(args,
			"--max-width", strconv.Itoa(spec.MaxWidth),
			"--max-height", strconv.Itoa(spec.MaxHeight),
		)
	}
	if !spec.ShowCursor {
		args = append(args, "--hide-cursor")
	}
	return args
}

// encodeWinNativeFrame writes a 16-byte big-endian TAWF header followed by raw
// Annex-B payload bytes. Used by tests and protocol tooling.
func encodeWinNativeFrame(w io.Writer, frame VideoFrame) error {
	if len(frame.Data) == 0 || len(frame.Data) > maxWinNativeFrameSize {
		return fmt.Errorf("invalid native frame size: %d", len(frame.Data))
	}
	var codecByte byte
	var flags byte
	switch normalizeCaptureCodec(frame.Codec) {
	case "h264":
		codecByte = winNativeCodecH264
	case "h265":
		codecByte = winNativeCodecH265
	case "h265_hdr":
		codecByte = winNativeCodecH265
		flags |= winNativeFlagHDR
	case "av1":
		codecByte = winNativeCodecAV1
	default:
		return fmt.Errorf("unsupported native frame codec: %q", frame.Codec)
	}
	if frame.KeyFrame {
		flags |= winNativeFlagKeyframe
	}
	if frame.Chroma444 {
		flags |= winNativeFlagChroma444
	}
	durUs := uint32(frame.Duration / time.Microsecond)
	if durUs == 0 {
		durUs = 16667
	}
	var hdr [winNativeHeaderSize]byte
	copy(hdr[0:4], winNativeFrameMagic[:])
	hdr[4] = codecByte
	hdr[5] = flags
	binary.BigEndian.PutUint16(hdr[6:8], winNativeLatencyUnits(frame.EncodeLatency))
	binary.BigEndian.PutUint32(hdr[8:12], durUs)
	binary.BigEndian.PutUint32(hdr[12:16], uint32(len(frame.Data)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err := w.Write(frame.Data)
	return err
}

// decodeWinNativeFrame reads one bounded TAWF length-prefixed Annex-B frame.
func decodeWinNativeFrame(r io.Reader, displayID string) (VideoFrame, error) {
	var hdr [winNativeHeaderSize]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return VideoFrame{}, err
	}
	if hdr[0] != winNativeFrameMagic[0] || hdr[1] != winNativeFrameMagic[1] ||
		hdr[2] != winNativeFrameMagic[2] || hdr[3] != winNativeFrameMagic[3] {
		return VideoFrame{}, errors.New("corrupt native capture frame magic")
	}
	var codec string
	switch hdr[4] {
	case winNativeCodecH264:
		codec = "h264"
	case winNativeCodecH265:
		codec = "h265"
	case winNativeCodecAV1:
		codec = "av1"
	default:
		return VideoFrame{}, fmt.Errorf("unknown native capture codec id %d", hdr[4])
	}
	flags := hdr[5]
	durUs := binary.BigEndian.Uint32(hdr[8:12])
	payloadLen := binary.BigEndian.Uint32(hdr[12:16])
	if payloadLen == 0 || payloadLen > maxWinNativeFrameSize {
		return VideoFrame{}, fmt.Errorf("native capture payload length out of range: %d", payloadLen)
	}
	data := make([]byte, payloadLen)
	if _, err := io.ReadFull(r, data); err != nil {
		return VideoFrame{}, err
	}
	dur := time.Duration(durUs) * time.Microsecond
	if dur < time.Millisecond || dur > 500*time.Millisecond {
		dur = 16667 * time.Microsecond
	}
	if (flags&winNativeFlagHDR) != 0 && codec == "h265" {
		codec = "h265_hdr"
	}
	return VideoFrame{
		DisplayID:     displayID,
		Codec:         codec,
		Data:          data,
		KeyFrame:      (flags & winNativeFlagKeyframe) != 0,
		Chroma444:     (flags & winNativeFlagChroma444) != 0,
		Timestamp:     time.Now().UTC(),
		Duration:      dur,
		EncodeLatency: time.Duration(binary.BigEndian.Uint16(hdr[6:8])) * winNativeLatencyUnit,
	}, nil
}

type winNativeControlCommand struct {
	Kind        string `json:"kind"`
	BitrateKbps int    `json:"bitrate_kbps,omitempty"`
	TargetFPS   int    `json:"target_fps,omitempty"`
	ShowCursor  *bool  `json:"show_cursor,omitempty"`
}

// winNativeBridgeSession manages a live subprocess speaking TAWF frames on
// stdout and newline-delimited JSON control commands on stdin.
type winNativeBridgeSession struct {
	cmd       *exec.Cmd
	stdinMu   sync.Mutex
	stdin     io.WriteCloser
	stdout    *bufio.Reader
	displayID string
	closeOnce sync.Once
}

func startWinNativeBridgeSession(ctx context.Context, helperPath string, args []string, displayID string, configure func(*exec.Cmd)) (*winNativeBridgeSession, error) {
	cmd := exec.CommandContext(ctx, helperPath, args...)
	cmd.Stderr = io.Discard
	if configure != nil {
		configure(cmd)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, err
	}
	return &winNativeBridgeSession{
		cmd:       cmd,
		stdin:     stdin,
		stdout:    bufio.NewReaderSize(stdout, 256*1024),
		displayID: displayID,
	}, nil
}

func (s *winNativeBridgeSession) sendControl(cmd winNativeControlCommand) error {
	raw, err := json.Marshal(cmd)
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

func (s *winNativeBridgeSession) RequestKeyframe() error {
	return s.sendControl(winNativeControlCommand{Kind: "keyframe"})
}

func (s *winNativeBridgeSession) Tune(bitrateKbps, targetFPS int) error {
	return s.sendControl(winNativeControlCommand{
		Kind:        "tune",
		BitrateKbps: bitrateKbps,
		TargetFPS:   targetFPS,
	})
}

func (s *winNativeBridgeSession) SetShowCursor(show bool) error {
	v := show
	return s.sendControl(winNativeControlCommand{Kind: "cursor", ShowCursor: &v})
}

func (s *winNativeBridgeSession) NextFrame() (VideoFrame, error) {
	return decodeWinNativeFrame(s.stdout, s.displayID)
}

func (s *winNativeBridgeSession) Close() error {
	var waitErr error
	s.closeOnce.Do(func() {
		_ = s.sendControl(winNativeControlCommand{Kind: "stop"})
		s.stdinMu.Lock()
		if s.stdin != nil {
			_ = s.stdin.Close()
			s.stdin = nil
		}
		s.stdinMu.Unlock()
		waitErr = s.cmd.Wait()
	})
	return waitErr
}
