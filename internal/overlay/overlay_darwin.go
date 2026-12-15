//go:build darwin

package overlay

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

type darwinOverlayEvent struct {
	Event    string `json:"event"`
	Shape    string `json:"shape,omitempty"`
	ImagePNG string `json:"image_png,omitempty"`
	HotspotX int    `json:"hotspot_x,omitempty"`
	HotspotY int    `json:"hotspot_y,omitempty"`
	Width    int    `json:"width,omitempty"`
	Height   int    `json:"height,omitempty"`
}

type darwinDriver struct {
	mu                 sync.Mutex
	conn               net.Conn
	writer             *bufio.Writer
	closed             bool
	onStopControl      func()
	onLocalMouseActive func()
	onAction           func(action string)
	onCursorShape      func(protocol.CursorShapeEvent)
}

// NewPlatformDriver returns the macOS Unix-socket overlay driver connected to TailConnect.app.
func NewPlatformDriver() Driver {
	return &darwinDriver{}
}

func darwinOverlaySockPath() string {
	if p := strings.TrimSpace(os.Getenv("TAILASSIST_DARWIN_OVERLAY_SOCK")); p != "" {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		cand := filepath.Join(home, "Library", "Caches", "TailAssist", "overlay.sock")
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return ""
}

func (d *darwinDriver) SetCallbacks(onStopControl func(), onLocalMouseActive func()) {
	d.mu.Lock()
	d.onStopControl = onStopControl
	d.onLocalMouseActive = onLocalMouseActive
	d.mu.Unlock()
}

func (d *darwinDriver) SetActionCallback(onAction func(action string)) {
	d.mu.Lock()
	d.onAction = onAction
	d.mu.Unlock()
}

func (d *darwinDriver) SetCursorShapeCallback(onShape func(protocol.CursorShapeEvent)) {
	d.mu.Lock()
	d.onCursorShape = onShape
	d.mu.Unlock()
}

func (d *darwinDriver) ensureConnLocked() error {
	if d.closed {
		return net.ErrClosed
	}
	if d.conn != nil && d.writer != nil {
		return nil
	}
	sockPath := darwinOverlaySockPath()
	if sockPath == "" {
		return os.ErrNotExist
	}
	conn, err := net.DialTimeout("unix", sockPath, 500*time.Millisecond)
	if err != nil {
		return err
	}
	d.conn = conn
	d.writer = bufio.NewWriterSize(conn, 8192)
	go d.readLoop(conn)
	return nil
}

func (d *darwinDriver) readLoop(conn net.Conn) {
	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 0, 64*1024), 256*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev darwinOverlayEvent
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		d.mu.Lock()
		stopCb := d.onStopControl
		mouseCb := d.onLocalMouseActive
		actionCb := d.onAction
		shapeCb := d.onCursorShape
		d.mu.Unlock()
		switch ev.Event {
		case "stop_control":
			if stopCb != nil {
				stopCb()
			}
		case "local_mouse_active":
			if mouseCb != nil {
				mouseCb()
			}
		case "pause_control", "clear_annotations", "focus_app":
			if actionCb != nil {
				actionCb(ev.Event)
			}
		case "cursor_shape":
			if shapeCb != nil && ev.Shape != "" {
				shapeCb(protocol.CursorShapeEvent{
					Shape:    ev.Shape,
					ImagePNG: ev.ImagePNG,
					HotspotX: ev.HotspotX,
					HotspotY: ev.HotspotY,
					Width:    ev.Width,
					Height:   ev.Height,
				})
			}
		}
	}
	d.mu.Lock()
	if d.conn == conn {
		_ = d.conn.Close()
		d.conn = nil
		d.writer = nil
	}
	d.mu.Unlock()
}

func (d *darwinDriver) Send(cmd Command) {
	// TailConnect.app's in-process NativeHIDSocketServer already notifies
	// LocalMouseTracker directly on every injected mouse event with zero IPC.
	if cmd.Kind == "remote_pointer" {
		return
	}
	raw, err := json.Marshal(cmd)
	if err != nil {
		return
	}
	raw = append(raw, '\n')

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}
	if err := d.ensureConnLocked(); err != nil {
		return
	}
	if _, err := d.writer.Write(raw); err != nil || d.writer.Flush() != nil {
		if d.conn != nil {
			_ = d.conn.Close()
			d.conn = nil
			d.writer = nil
		}
		if err := d.ensureConnLocked(); err == nil {
			_, _ = d.writer.Write(raw)
			_ = d.writer.Flush()
		}
	}
}

func (d *darwinDriver) Close() error {
	d.mu.Lock()
	d.closed = true
	conn := d.conn
	d.conn = nil
	d.writer = nil
	d.mu.Unlock()
	if conn != nil {
		return conn.Close()
	}
	return nil
}
