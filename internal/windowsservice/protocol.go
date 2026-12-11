// Package windowsservice implements the opt-in Windows secure-desktop broker.
// Its transport is local only; authorization remains with TailAssist's control lease.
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

	"github.com/itsarvinddev/tailassist/internal/protocol"
)

const ServiceName = "TailAssistRemoteUnlock"
const PipeName = `\\.\pipe\TailAssist.RemoteUnlock.v1`
const MaxMessage = 64 << 10
const MaxPixels = 1920 * 1080
const LeaseDuration = 5 * time.Second

var ErrUnavailable = errors.New("Windows remote unlock service unavailable")
var ErrLease = errors.New("remote control lease is missing or expired")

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
	switch r.Command {
	case "status", "grant", "revoke", "release":
		if r.Event != nil || r.Width != 0 || r.Height != 0 || r.MonitorIndex != 0 {
			return errors.New("unexpected command fields")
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
		return r.Event.Validate()
	case "capture":
		if r.MonitorIndex < 0 || r.MonitorIndex > 15 || r.Event != nil || r.Width < 320 || r.Height < 200 || r.Width > 1920 || r.Height > 1080 || r.Width*r.Height > MaxPixels {
			return errors.New("capture bounds exceeded")
		}
	default:
		return errors.New("unknown service command")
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

// remoteError distinguishes a cleanly framed protocol-level error returned by
// the peer/worker from pipe I/O, framing, or timeout failures.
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
	if p.Width < 320 || p.Height < 200 || p.Width > 1920 || p.Height > 1080 || p.Width*p.Height > MaxPixels || p.Bytes != p.Width*p.Height*4 {
		return p, Frame{}, errors.New("invalid frame size")
	}
	f := Frame{Width: p.Width, Height: p.Height, Pixels: make([]byte, p.Bytes)}
	_, err := io.ReadFull(r, f.Pixels)
	return p, f, err
}

// lease is bound to the verified process and active Windows session, never a caller-supplied identity.
type lease struct {
	mu           sync.Mutex
	pid, session uint32
	birth        uint64
	until        time.Time
}

func (l *lease) grant(pid, session uint32, now time.Time, processBirth ...uint64) error {
	birth := uint64(0)
	if len(processBirth) > 0 {
		birth = processBirth[0]
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pid != 0 && now.Before(l.until) && (l.pid != pid || l.birth != birth) {
		return fmt.Errorf("another host process owns remote unlock")
	}
	l.pid = pid
	l.session = session
	l.birth = birth
	l.until = now.Add(LeaseDuration)
	return nil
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
	return true
}

// brokerPipeSDDL builds the broker named-pipe security descriptor: explicit
// LocalSystem owner (O:SY — LocalSystem's default token owner on Windows is
// BUILTIN\Administrators), deny network logons (NU), grant full control to
// LocalSystem (SY), and grant the installing owner
// read/write/attributes/control/synchronize (0x0012019b) WITHOUT
// FILE_CREATE_PIPE_INSTANCE (0x0004).
func brokerPipeSDDL(ownerSID string) string {
	return "O:SYD:P(D;;GA;;;NU)(A;;GA;;;SY)(A;;0x0012019b;;;" + ownerSID + ")"
}

// matchServiceBinaryPath verifies that SCM's lpBinaryPathName resolves cleanly
// to expectedServicePath with no extra arguments or unquoted-space ambiguity.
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
