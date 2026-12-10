//go:build darwin && !cgo

package input

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/itsarvinddev/tailassist/internal/protocol"
)

type darwinHIDCmd struct {
	Kind      string   `json:"kind"`
	X         float64  `json:"x,omitempty"`
	Y         float64  `json:"y,omitempty"`
	Button    string   `json:"button,omitempty"`
	Pressed   bool     `json:"pressed,omitempty"`
	DeltaX    float64  `json:"delta_x,omitempty"`
	DeltaY    float64  `json:"delta_y,omitempty"`
	Keycode   uint16   `json:"keycode,omitempty"`
	Modifiers []string `json:"modifiers,omitempty"`
}

// DarwinInjector delivers live macOS CoreGraphics mouse and keyboard events
// even when tailassist-desktop is cross-compiled with CGO_ENABLED=0 by piping
// low-latency JSON HID commands to the native macOS Swift helper binary
// (`tailassist-hid`) bundled beside the executable inside TailAssist.app.
type DarwinInjector struct {
	mu             sync.Mutex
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

// Probe checks whether tailassist-hid is present and macOS Accessibility
// permission (`AXIsProcessTrusted`) is granted.
func (i *DarwinInjector) Probe() (bool, string) {
	i.mu.Lock()
	defer i.mu.Unlock()

	if time.Since(i.probeCachedAt) < 2*time.Second && !i.probeCachedAt.IsZero() {
		return i.probeReady, i.probeHint
	}

	helper := i.resolveHelperLocked()
	if helper == "" {
		i.probeCachedAt = time.Now()
		i.probeReady = false
		i.probeHint = "Install TailAssist.app (with tailassist-hid) and enable Accessibility permission for remote control."
		return false, i.probeHint
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, helper, "--probe").Output()
	i.probeCachedAt = time.Now()
	if err != nil {
		i.probeReady = false
		i.probeHint = "Unable to probe macOS Accessibility permission; grant Accessibility to TailAssist in System Settings."
		return false, i.probeHint
	}
	if strings.Contains(string(out), `"trusted":true`) {
		i.probeReady = true
		i.probeHint = ""
		return true, ""
	}
	i.probeReady = false
	i.probeHint = "Enable Accessibility for TailAssist in System Settings -> Privacy & Security -> Accessibility."
	return false, i.probeHint
}

func (i *DarwinInjector) ensureHelperLocked() error {
	if i.cmd != nil && i.writer != nil {
		return nil
	}
	helper := i.resolveHelperLocked()
	if helper == "" {
		return fmt.Errorf("%w: tailassist-hid helper not found in TailAssist.app bundle", ErrNotImplemented)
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
	if err := i.ensureHelperLocked(); err != nil {
		return err
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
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
	if ev.Kind == protocol.InputReleaseAll {
		return i.ReleaseAll(ctx)
	}
	i.mu.Lock()
	defer i.mu.Unlock()

	switch ev.Kind {
	case protocol.InputMouseMove:
		return i.writeCmdLocked(darwinHIDCmd{
			Kind:      "mouse_move",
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
			X:         ev.X,
			Y:         ev.Y,
			Button:    string(ev.Button),
			Pressed:   ev.Pressed,
			Modifiers: ev.Modifiers,
		})
	case protocol.InputMouseWheel:
		return i.writeCmdLocked(darwinHIDCmd{
			Kind:   "mouse_wheel",
			DeltaX: ev.DeltaX,
			DeltaY: ev.DeltaY,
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
			Keycode:   code,
			Modifiers: ev.Modifiers,
		})
	}
	return nil
}

func (i *DarwinInjector) ReleaseAll(_ context.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.writer != nil {
		_ = i.writeCmdLocked(darwinHIDCmd{Kind: "release_all"})
	}
	clear(i.pressedKeys)
	clear(i.pressedButtons)
	return nil
}

func (i *DarwinInjector) Close() error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.writer != nil {
		_ = i.writeCmdLocked(darwinHIDCmd{Kind: "release_all"})
	}
	i.closeHelperLocked()
	clear(i.pressedKeys)
	clear(i.pressedButtons)
	return nil
}
