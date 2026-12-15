//go:build darwin && !cgo

package input

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

type darwinHIDCmd struct {
	Kind      string  `json:"kind"`
	DisplayID string  `json:"capture_id,omitempty"`
	X         float64 `json:"x"`
	Y         float64 `json:"y"`
	Button    string  `json:"button,omitempty"`
	Pressed   bool    `json:"pressed,omitempty"`
	DeltaX    float64 `json:"delta_x,omitempty"`
	DeltaY    float64 `json:"delta_y,omitempty"`
	// A pointer: virtual key code 0 is the A key and must not be omitted.
	Keycode   *uint16  `json:"keycode,omitempty"`
	Modifiers []string `json:"modifiers,omitempty"`
	Text      string   `json:"text,omitempty"`
}

// DarwinInjector delivers live macOS CoreGraphics mouse and keyboard events
// even when tailassist-desktop is cross-compiled with CGO_ENABLED=0.
//
// Primary path: connects over the owner-only Unix domain socket exposed by the
// host TailConnect.app Swift process (TAILASSIST_DARWIN_HID_SOCK) so both
// AXIsProcessTrusted() and CGEventPost() run directly under TailConnect.app's
// own TCC bundle identity (dev.itsarvind.tailassist).
//
// Fallback path (CLI/standalone outside TailConnect.app): spawns tailassist-hid.
type DarwinInjector struct {
	mu             sync.Mutex
	sockConn       net.Conn
	sockWriter     *bufio.Writer
	helperPath     string
	cmd            *exec.Cmd
	stdin          io.WriteCloser
	writer         *bufio.Writer
	probeCachedAt  time.Time
	probeReady     bool
	probeHint      string
	pressedKeys    map[uint16]struct{}
	pressedButtons map[protocol.MouseButton]struct{}
}

// NewPlatformInjector returns the macOS CoreGraphics HID injector.
func NewPlatformInjector() Injector {
	return &DarwinInjector{
		pressedKeys:    make(map[uint16]struct{}),
		pressedButtons: make(map[protocol.MouseButton]struct{}),
	}
}

func (i *DarwinInjector) BackendName() string { return "darwin-cgevent" }

func darwinHIDSockPath() string {
	if p := strings.TrimSpace(os.Getenv("TAILASSIST_DARWIN_HID_SOCK")); p != "" {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		cand := filepath.Join(home, "Library", "Caches", "TailAssist", "hid.sock")
		if _, statErr := os.Stat(cand); statErr == nil {
			return cand
		}
	}
	return ""
}

type darwinHIDProbeResp struct {
	Trusted   bool   `json:"trusted"`
	AX        bool   `json:"ax"`
	PostEvent bool   `json:"post_event"`
	Signed    bool   `json:"signed"`
	Adhoc     bool   `json:"adhoc"`
	TeamID    string `json:"team_id"`
}

func probeUnixHIDSocket(sockPath string) (resp darwinHIDProbeResp, ok bool) {
	conn, err := net.DialTimeout("unix", sockPath, 600*time.Millisecond)
	if err != nil {
		return darwinHIDProbeResp{}, false
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(1 * time.Second))
	if _, err := conn.Write([]byte("{\"kind\":\"probe\"}\n")); err != nil {
		return darwinHIDProbeResp{}, false
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return darwinHIDProbeResp{}, false
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &resp); err == nil {
		return resp, true
	}
	return darwinHIDProbeResp{Trusted: strings.Contains(line, `"trusted":true`)}, true
}

func (i *DarwinInjector) resolveHelperLocked() string {
	if i.helperPath != "" {
		if _, err := os.Stat(i.helperPath); err == nil {
			return i.helperPath
		}
		i.helperPath = ""
	}
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), "tailassist-hid")
		if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
			i.helperPath = cand
			return cand
		}
	}
	if p, err := exec.LookPath("tailassist-hid"); err == nil {
		i.helperPath = p
		return p
	}
	return ""
}

// Probe checks macOS Accessibility trust via TailConnect.app's in-process
// AXIsProcessTrusted() bridge (or tailassist-hid fallback).
func (i *DarwinInjector) Probe() (bool, string) {
	i.mu.Lock()
	defer i.mu.Unlock()

	cacheTTL := 1 * time.Second
	if !i.probeReady {
		cacheTTL = 400 * time.Millisecond
	}
	if time.Since(i.probeCachedAt) < cacheTTL && !i.probeCachedAt.IsZero() {
		return i.probeReady, i.probeHint
	}

	if sockPath := darwinHIDSockPath(); sockPath != "" {
		if resp, ok := probeUnixHIDSocket(sockPath); ok {
			i.probeCachedAt = time.Now()
			if resp.Trusted {
				i.probeReady = true
				i.probeHint = ""
				return true, ""
			}
			i.probeReady = false
			i.probeHint = "In System Settings > Privacy & Security > Accessibility, enable the copy of TailConnect you are using."
			if resp.Adhoc {
				i.probeHint += " If an older build is listed, use the + button to select the current app, then reopen it."
			}
			return false, i.probeHint
		}
	}

	helper := i.resolveHelperLocked()
	if helper == "" {
		i.probeCachedAt = time.Now()
		i.probeReady = false
		i.probeHint = "Open TailConnect.app and enable Accessibility permission for live remote control."
		return false, i.probeHint
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, helper, "--probe").Output()
	i.probeCachedAt = time.Now()
	if err != nil {
		i.probeReady = false
		i.probeHint = "Unable to probe macOS Accessibility permission; grant Accessibility to TailConnect in System Settings."
		return false, i.probeHint
	}
	if strings.Contains(string(out), `"trusted":true`) {
		i.probeReady = true
		i.probeHint = ""
		return true, ""
	}
	i.probeReady = false
	i.probeHint = "Enable Accessibility for TailConnect in System Settings -> Privacy & Security -> Accessibility."
	return false, i.probeHint
}

func (i *DarwinInjector) ensureSockLocked(sockPath string) error {
	if i.sockConn != nil && i.sockWriter != nil {
		return nil
	}
	conn, err := net.DialTimeout("unix", sockPath, 800*time.Millisecond)
	if err != nil {
		return err
	}
	i.sockConn = conn
	i.sockWriter = bufio.NewWriterSize(conn, 4096)
	return nil
}

func (i *DarwinInjector) closeSockLocked() {
	if i.sockConn != nil {
		_ = i.sockConn.Close()
		i.sockConn = nil
	}
	i.sockWriter = nil
}

func (i *DarwinInjector) ensureHelperLocked() error {
	if i.cmd != nil && i.writer != nil {
		return nil
	}
	helper := i.resolveHelperLocked()
	if helper == "" {
		return fmt.Errorf("%w: tailassist-hid helper not found in TailConnect.app bundle", ErrNotImplemented)
	}
	cmd := exec.Command(helper)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("open tailassist-hid stdin: %w", err)
	}
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return fmt.Errorf("start tailassist-hid: %w", err)
	}
	i.cmd = cmd
	i.stdin = stdin
	i.writer = bufio.NewWriterSize(stdin, 4096)
	return nil
}

func (i *DarwinInjector) writeCmdLocked(c darwinHIDCmd) error {
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')

	if sockPath := darwinHIDSockPath(); sockPath != "" {
		if err := i.ensureSockLocked(sockPath); err == nil {
			if _, wErr := i.sockWriter.Write(raw); wErr == nil {
				if fErr := i.sockWriter.Flush(); fErr == nil {
					return nil
				}
			}
			i.closeSockLocked()
			// Retry once on fresh connection in case the socket was reset.
			if err := i.ensureSockLocked(sockPath); err == nil {
				if _, wErr := i.sockWriter.Write(raw); wErr == nil {
					if fErr := i.sockWriter.Flush(); fErr == nil {
						return nil
					}
				}
				i.closeSockLocked()
			}
		}
	}

	// The standalone helper only knows the primary display. Never reroute
	// a pinned GUI request after the application socket disappears.
	if c.DisplayID != "" {
		return ErrPermissionDenied
	}
	if err := i.ensureHelperLocked(); err != nil {
		return err
	}
	if _, err := i.writer.Write(raw); err != nil {
		i.closeHelperLocked()
		return err
	}
	if err := i.writer.Flush(); err != nil {
		i.closeHelperLocked()
		return err
	}
	return nil
}

func (i *DarwinInjector) closeHelperLocked() {
	if i.stdin != nil {
		_ = i.stdin.Close()
		i.stdin = nil
	}
	i.writer = nil
	if i.cmd != nil {
		cmd := i.cmd
		i.cmd = nil
		go func() { _ = cmd.Wait() }()
	}
}

func (i *DarwinInjector) Inject(ctx context.Context, ev protocol.InputEvent) error {
	return i.InjectOnDisplay(ctx, ev, "")
}

// InjectOnDisplay takes an identity from the host's capture session. The
// display_id on a network InputEvent never selects the operating system target.
func (i *DarwinInjector) InjectOnDisplay(ctx context.Context, ev protocol.InputEvent, displayID string) error {
	if ev.Kind == protocol.InputReleaseAll {
		return i.ReleaseAll(ctx)
	}
	i.mu.Lock()
	defer i.mu.Unlock()

	switch ev.Kind {
	case protocol.InputMouseMove:
		return i.writeCmdLocked(darwinHIDCmd{
			Kind:      "mouse_move",
			DisplayID: displayID,
			X:         ev.X,
			Y:         ev.Y,
			Modifiers: ev.Modifiers,
		})
	case protocol.InputMouseButton:
		if ev.Pressed {
			i.pressedButtons[ev.Button] = struct{}{}
		} else {
			delete(i.pressedButtons, ev.Button)
		}
		return i.writeCmdLocked(darwinHIDCmd{
			Kind:      "mouse_button",
			DisplayID: displayID,
			X:         ev.X,
			Y:         ev.Y,
			Button:    string(ev.Button),
			Pressed:   ev.Pressed,
			Modifiers: ev.Modifiers,
		})
	case protocol.InputMouseWheel:
		return i.writeCmdLocked(darwinHIDCmd{
			Kind:      "mouse_wheel",
			DisplayID: displayID,
			DeltaX:    ev.DeltaX,
			DeltaY:    ev.DeltaY,
		})
	case protocol.InputKeyDown, protocol.InputKeyUp:
		code, ok := HIDToDarwinKeyCode(ev.HIDCode)
		if !ok {
			return nil
		}
		if ev.Kind == protocol.InputKeyDown {
			i.pressedKeys[code] = struct{}{}
		} else {
			delete(i.pressedKeys, code)
		}
		return i.writeCmdLocked(darwinHIDCmd{
			Kind:      string(ev.Kind),
			Keycode:   &code,
			Modifiers: ev.Modifiers,
		})
	case protocol.InputTypeText:
		return i.writeCmdLocked(darwinHIDCmd{
			Kind: "type_text",
			Text: ev.Text,
		})
	}
	return nil
}

// InjectText implements UnicodeTextInjector via the native macOS HID bridge
// (CGEventKeyboardSetUnicodeString) when connected over the in-app Unix socket,
// falling back to ASCII HID strokes when running only with the legacy helper.
func (i *DarwinInjector) InjectText(ctx context.Context, text string) error {
	if darwinHIDSockPath() != "" {
		return i.Inject(ctx, protocol.InputEvent{
			Kind: protocol.InputTypeText,
			Text: text,
		})
	}
	for _, stroke := range TextToKeyEvents(text) {
		if err := i.Inject(ctx, stroke); err != nil {
			return err
		}
	}
	return nil
}

func (i *DarwinInjector) ReleaseAll(_ context.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.sockWriter != nil || i.writer != nil {
		_ = i.writeCmdLocked(darwinHIDCmd{Kind: "release_all"})
	}
	clear(i.pressedKeys)
	clear(i.pressedButtons)
	return nil
}

func (i *DarwinInjector) Close() error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.sockWriter != nil || i.writer != nil {
		_ = i.writeCmdLocked(darwinHIDCmd{Kind: "release_all"})
	}
	i.closeSockLocked()
	i.closeHelperLocked()
	clear(i.pressedKeys)
	clear(i.pressedButtons)
	return nil
}
