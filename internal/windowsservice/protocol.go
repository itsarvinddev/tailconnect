package windowsservice

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

const ServiceName = "TailAssistRemoteUnlock"
const PipeName = `\\.\pipe\TailAssist.RemoteUnlock.v1`
const MaxMessage = 64 << 10

const (
	MaxCaptureWidth  = 1920
	MaxCaptureHeight = 1080
	MaxPixels        = MaxCaptureWidth * MaxCaptureHeight
)
const LeaseDuration = 5 * time.Second

const (
	ModePointer = "pointer"
	ModeFull    = "full"
)

var ErrUnavailable = errors.New("Windows remote unlock service unavailable")
var ErrLease = errors.New("remote control lease is missing or expired")
var ErrFullLease = errors.New("this action on the secure desktop requires a full remote unlock lease")

type Status struct {
	Installed   bool   `json:"installed"`
	Ready       bool   `json:"ready"`
	Active      bool   `json:"active"`
	Hint        string `json:"hint"`
	ServicePath string `json:"service_path,omitempty"`
	ClientPath  string `json:"client_path,omitempty"`
}
type Frame struct {
	Width, Height int
	Pixels        []byte
}
type request struct {
	MonitorIndex int                  `json:"monitor_index,omitempty"`
	Command      string               `json:"command"`
	Mode         string               `json:"mode,omitempty"`
	Event        *protocol.InputEvent `json:"event,omitempty"`
	Width        int                  `json:"width,omitempty"`
	Height       int                  `json:"height,omitempty"`
}
type response struct {
	Error  string  `json:"error,omitempty"`
	Status *Status `json:"status,omitempty"`
	Width  int     `json:"width,omitempty"`
	Height int     `json:"height,omitempty"`
	Bytes  int     `json:"bytes,omitempty"`
}

func (r request) validate() error {
	if r.Command != "grant" && r.Mode != "" {
		return errors.New("unexpected command fields")
	}
	switch r.Command {
	case "status", "grant", "revoke", "release", "sas":
		if r.Event != nil || r.Width != 0 || r.Height != 0 || r.MonitorIndex != 0 {
			return errors.New("unexpected command fields")
		}
		if r.Command == "grant" && r.Mode != ModePointer && r.Mode != ModeFull {
			return errors.New("grant requires a pointer or full lease mode")
		}
	case "input":
		if r.Event == nil {
			return errors.New("missing input")
		}
		if r.Width != 0 || r.Height != 0 || r.MonitorIndex != 0 || len(r.Event.Modifiers) > 8 {
			return errors.New("invalid input command")
		}
		if r.Event.Kind == protocol.InputTypeText {
			return errors.New("text injection unavailable on secure desktop; use HID keys")
		}
		if r.Event.Kind == protocol.InputSecureAttention {
			return errors.New("secure attention is a separate service command")
		}
		return r.Event.Validate()
	case "capture":
		if r.MonitorIndex < 0 || r.MonitorIndex > 15 || r.Event != nil || r.Width < 320 || r.Height < 200 || r.Width > MaxCaptureWidth || r.Height > MaxCaptureHeight || r.Width*r.Height > MaxPixels {
			return errors.New("capture bounds exceeded")
		}
	default:
		return errors.New("unknown service command")
	}
	return nil
}

func leaseAllows(mode string, r request) error {
	switch r.Command {
	case "sas":
		if mode != ModeFull {
			return ErrFullLease
		}
	case "input":
		if r.Event == nil {
			return errors.New("missing input")
		}
		switch r.Event.Kind {
		case protocol.InputMouseMove, protocol.InputMouseWheel, protocol.InputReleaseAll:
		case protocol.InputMouseButton:
			if r.Event.Pressed && mode != ModeFull {
				return ErrFullLease
			}
		default:
			if mode != ModeFull {
				return ErrFullLease
			}
		}
	}
	if mode != ModePointer && mode != ModeFull {
		return ErrLease
	}
	return nil
}
func writeMessage(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) > MaxMessage {
		return errors.New("message too large")
	}
	var h [4]byte
	binary.LittleEndian.PutUint32(h[:], uint32(len(b)))
	if n, e := w.Write(h[:]); e != nil {
		return e
	} else if n != len(h) {
		return io.ErrShortWrite
	}
	n, e := w.Write(b)
	if e != nil {
		return e
	}
	if n != len(b) {
		return io.ErrShortWrite
	}
	return nil
}
func readMessage(r io.Reader, v any) error {
	var h [4]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return err
	}
	n := binary.LittleEndian.Uint32(h[:])
	if n == 0 || n > MaxMessage {
		return errors.New("message size out of bounds")
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("trailing message content")
	}
	return nil
}

func readBounded(r io.Reader, max int) ([]byte, error) {
	b, e := io.ReadAll(io.LimitReader(r, int64(max)+1))
	if e != nil {
		return nil, e
	}
	if len(b) > max {
		return nil, errors.New("file too large")
	}
	return b, nil
}

type remoteError string

func (e remoteError) Error() string { return string(e) }

func readResponse(r io.Reader) (response, Frame, error) {
	var p response
	if err := readMessage(r, &p); err != nil {
		return p, Frame{}, err
	}
	if p.Error != "" {
		if p.Bytes != 0 || p.Width != 0 || p.Height != 0 {
			return p, Frame{}, errors.New("malformed error response")
		}
		return p, Frame{}, remoteError(p.Error)
	}
	if p.Bytes == 0 {
		if p.Width != 0 || p.Height != 0 {
			return p, Frame{}, errors.New("invalid empty frame")
		}
		return p, Frame{}, nil
	}
	if p.Width < 320 || p.Height < 200 || p.Width > MaxCaptureWidth || p.Height > MaxCaptureHeight || p.Width*p.Height > MaxPixels || p.Bytes != p.Width*p.Height*4 {
		return p, Frame{}, errors.New("invalid frame size")
	}
	f := Frame{Width: p.Width, Height: p.Height, Pixels: make([]byte, p.Bytes)}
	_, err := io.ReadFull(r, f.Pixels)
	return p, f, err
}

type lease struct {
	mu           sync.Mutex
	pid, session uint32
	birth        uint64
	until        time.Time
	mode         string
	epoch        uint64
}

func (l *lease) grant(pid, session uint32, now time.Time, mode string, processBirth ...uint64) (uint64, error) {
	birth := uint64(0)
	if len(processBirth) > 0 {
		birth = processBirth[0]
	}
	if mode != ModePointer && mode != ModeFull {
		return 0, errors.New("invalid lease mode")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	live := l.pid != 0 && now.Before(l.until)
	if live && (l.pid != pid || l.birth != birth) {
		return 0, fmt.Errorf("another host process owns remote unlock")
	}
	if !live || l.session != session {
		l.epoch++
	}
	l.pid = pid
	l.session = session
	l.birth = birth
	l.until = now.Add(LeaseDuration)
	l.mode = mode
	return l.epoch, nil
}

func (l *lease) heldMode(pid, session uint32, now time.Time, processBirth ...uint64) (string, uint64, bool) {
	birth := uint64(0)
	if len(processBirth) > 0 {
		birth = processBirth[0]
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pid == pid && l.session == session && l.birth == birth && now.Before(l.until) {
		return l.mode, l.epoch, true
	}
	return "", 0, false
}

type inputOwner struct {
	epoch uint64
	mode  string
}

func (o inputOwner) mustRelease(epoch uint64, mode string) bool {
	return o.epoch != epoch || (o.mode == ModeFull && mode != ModeFull)
}

func reuseWorker(o inputOwner, epoch uint64, mode string, release func() error) (inputOwner, error) {
	if o.mustRelease(epoch, mode) {
		if e := release(); e != nil {
			return o, e
		}
	}
	return inputOwner{epoch: epoch, mode: mode}, nil
}
func (l *lease) valid(pid, session uint32, now time.Time, processBirth ...uint64) bool {
	birth := uint64(0)
	if len(processBirth) > 0 {
		birth = processBirth[0]
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.pid == pid && l.session == session && l.birth == birth && now.Before(l.until)
}
func (l *lease) revoke(pid uint32, processBirth ...uint64) bool {
	birth := uint64(0)
	if len(processBirth) > 0 {
		birth = processBirth[0]
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if pid != 0 && (l.pid != pid || l.birth != birth) {
		return false
	}
	l.pid = 0
	l.until = time.Time{}
	l.mode = ""
	return true
}
func (l *lease) active(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.pid != 0 && now.Before(l.until)
}

func (l *lease) expired(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.pid != 0 && !now.Before(l.until)
}

func (l *lease) expire(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pid == 0 || now.Before(l.until) {
		return false
	}
	l.pid = 0
	l.until = time.Time{}
	l.mode = ""
	return true
}

var errNotConsole = errors.New("host must be in the active console session")

// SendSAS targets whichever console session is active when it runs, so re-check session ownership after releasing held input.
func sendSASToSession(session uint32, activeSession func() uint32, release func(), send func()) error {
	if session != activeSession() {
		return errNotConsole
	}
	release()
	if session != activeSession() {
		return errNotConsole
	}
	send()
	return nil
}

// LocalSystem's default token owner is
// BUILTIN\Administrators so O:SY must be explicit, and 0x0012019b omits
// FILE_CREATE_PIPE_INSTANCE (0x0004).
func brokerPipeSDDL(ownerSID string) string {
	return "O:SYD:P(D;;GA;;;NU)(A;;GA;;;SY)(A;;0x0012019b;;;" + ownerSID + ")"
}

func matchServiceBinaryPath(binaryPathName, expectedServicePath string) bool {
	raw := strings.TrimSpace(binaryPathName)
	expected := strings.TrimSpace(expectedServicePath)
	if raw == "" || expected == "" {
		return false
	}
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		inner := raw[1 : len(raw)-1]
		if strings.ContainsRune(inner, '"') {
			return false
		}
		return strings.EqualFold(inner, expected)
	}
	if strings.ContainsAny(raw, " \t\"") {
		return false
	}
	return strings.EqualFold(raw, expected)
}

const workerPipePrefix = `\\.\pipe\TailAssist.RemoteUnlock.Worker.`

func validWorkerPipe(name string) bool {
	if !strings.HasPrefix(name, workerPipePrefix) {
		return false
	}
	suffix := strings.TrimPrefix(name, workerPipePrefix)
	if len(suffix) != 64 {
		return false
	}
	_, e := hex.DecodeString(suffix)
	return e == nil
}
