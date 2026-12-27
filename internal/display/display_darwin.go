//go:build darwin

package display

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/appname"
)

type darwinLine struct {
	data []byte
	err  error
}

type darwinProcess struct {
	path    string
	cmd     *exec.Cmd
	in      io.WriteCloser
	lines   chan darwinLine
	closing chan struct{}
	done    chan struct{}
	pending int
}

func newBackend() backend {
	exe, err := os.Executable()
	if err != nil {
		return &unsupportedBackend{"coregraphics", "The native display helper is unavailable."}
	}
	path := appname.InstalledPath(filepath.Dir(exe), "tailconnect-display")
	if stat, err := os.Stat(path); err != nil || stat.IsDir() {
		return &unsupportedBackend{"coregraphics", "Install the macOS app bundle with its native display helper to manage displays."}
	}
	return &darwinBackend{path: path}
}
func (b *darwinProcess) start() error {
	if b.running() {
		return nil
	}
	if b.cmd != nil {
		return fmt.Errorf("native display helper process exited")
	}
	cmd := exec.Command(b.path)
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		_ = in.Close()
		return err
	}
	if err = cmd.Start(); err != nil {
		_ = in.Close()
		_ = out.Close()
		return err
	}
	lines := make(chan darwinLine, 8)
	closing := make(chan struct{})
	done := make(chan struct{})
	b.cmd = cmd
	b.in = in
	b.lines = lines
	b.closing = closing
	b.done = done
	go func() {
		defer close(done)
		defer close(lines)
		reader := bufio.NewReader(out)
		for {
			line, readErr := reader.ReadBytes('\n')
			if len(line) > 0 {
				select {
				case lines <- darwinLine{data: line}:
				case <-closing:
				}
			}
			if readErr != nil {
				if readErr != io.EOF {
					select {
					case lines <- darwinLine{err: readErr}:
					case <-closing:
					}
				}
				break
			}
		}
		_ = cmd.Wait()
	}()
	return nil
}

func (b *darwinProcess) readReplyLine(ctx context.Context, preserveOnCancel bool) ([]byte, error) {
	select {
	case <-ctx.Done():
		if !preserveOnCancel {
			_ = b.close()
		}
		return nil, ctx.Err()
	case line, ok := <-b.lines:
		if !ok {
			_ = b.close()
			return nil, fmt.Errorf("native display helper: %w", io.EOF)
		}
		if line.err != nil {
			_ = b.close()
			return nil, fmt.Errorf("native display helper: %w", line.err)
		}
		b.pending--
		return line.data, nil
	}
}

func (b *darwinProcess) drainStaleReplies(ctx context.Context, preserveOnCancel bool) error {
	for b.pending > 0 {
		if _, err := b.readReplyLine(ctx, preserveOnCancel); err != nil {
			return err
		}
	}
	return nil
}

func (b *darwinProcess) call(ctx context.Context, action, id string, mode Mode, target any, preserveOnCancel bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := b.start(); err != nil {
		return err
	}
	request := struct {
		Action string `json:"action"`
		ID     string `json:"id,omitempty"`
		Mode   Mode   `json:"mode"`
	}{action, id, mode}
	callCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	if err := b.drainStaleReplies(callCtx, preserveOnCancel); err != nil {
		return err
	}

	payload, err := json.Marshal(request)
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	if _, err := b.in.Write(payload); err != nil {
		_ = b.close()
		return fmt.Errorf("native display helper: %w", err)
	}
	b.pending++

	data, err := b.readReplyLine(callCtx, preserveOnCancel)
	if err != nil {
		return err
	}
	type reply struct {
		Data  json.RawMessage `json:"data"`
		Error string          `json:"error,omitempty"`
	}
	var r reply
	if err := json.Unmarshal(data, &r); err != nil {
		_ = b.close()
		return fmt.Errorf("native display helper: %w", err)
	}
	if r.Error != "" {
		return fmt.Errorf("native display helper: %s", r.Error)
	}
	if target != nil {
		return json.Unmarshal(r.Data, target)
	}
	return nil
}

// macOS CoreGraphics snapshots virtual display mode tables per process, so each virtual display uses its own owner process and topology queries use fresh short-lived inspector processes.
type darwinBackend struct {
	path  string
	owned map[string]*darwinProcess
}

func (b *darwinBackend) pruneExited() {
	for id, p := range b.owned {
		if !p.running() {
			_ = p.close()
			delete(b.owned, id)
		}
	}
}
func (b *darwinBackend) ownedVirtualIDs() []string {
	b.pruneExited()
	ids := make([]string, 0, len(b.owned))
	for id := range b.owned {
		ids = append(ids, id)
	}
	return ids
}
func (b *darwinBackend) status(ctx context.Context) (Status, error) {
	b.pruneExited()
	inspector := &darwinProcess{path: b.path}
	defer inspector.close()
	var s Status
	if err := inspector.call(ctx, "status", "", Mode{}, &s, false); err != nil {
		return s, err
	}
	for i := range s.Displays {
		if _, ok := b.owned[s.Displays[i].ID]; ok {
			s.Displays[i].Virtual = true
			s.Displays[i].Name = "TailConnect virtual display " + s.Displays[i].ID
		}
	}
	return s, nil
}
func (b *darwinBackend) create(ctx context.Context, m Mode) (Display, error) {
	b.pruneExited()
	if len(b.owned) >= maxVirtualDisplays {
		return Display{}, fmt.Errorf("at most four TailConnect virtual displays may be active")
	}
	process := &darwinProcess{path: b.path}
	var d Display
	if err := process.call(ctx, "create", "", m, &d, false); err != nil {
		_ = process.close()
		return d, err
	}
	if !modeMatches(d.Current, m) {
		_ = process.close()
		return Display{}, fmt.Errorf("WindowServer activated a different virtual display mode")
	}
	if b.owned == nil {
		b.owned = make(map[string]*darwinProcess)
	}
	b.owned[d.ID] = process
	return d, nil
}
func (b *darwinBackend) remove(ctx context.Context, id string) error {
	b.pruneExited()
	process, ok := b.owned[id]
	if !ok {
		return ErrNotFound
	}
	err := process.call(ctx, "remove", id, Mode{}, nil, false)
	_ = process.close()
	delete(b.owned, id)
	return err
}
func (b *darwinBackend) setMode(ctx context.Context, id string, m Mode) error {
	b.pruneExited()
	if process, ok := b.owned[id]; ok {
		err := process.call(ctx, "mode", id, m, nil, true)
		if !process.running() {
			delete(b.owned, id)
		}
		return err
	}
	inspector := &darwinProcess{path: b.path}
	defer inspector.close()
	return inspector.call(ctx, "mode", id, m, nil, false)
}
func (b *darwinBackend) close() error {
	for id, process := range b.owned {
		_ = process.close()
		delete(b.owned, id)
	}
	return nil
}
func (b *darwinProcess) close() error {
	if b.cmd == nil {
		return nil
	}
	cmd := b.cmd
	closing := b.closing
	done := b.done
	in := b.in
	b.cmd = nil
	b.in = nil
	b.lines = nil
	b.closing = nil
	b.done = nil
	b.pending = 0
	if closing != nil {
		close(closing)
	}
	if in != nil {
		_ = in.Close()
	}
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	if done != nil {
		<-done
	}
	return nil
}

func (b *darwinProcess) running() bool {
	if b.cmd == nil {
		return false
	}
	select {
	case <-b.done:
		return false
	default:
		return true
	}
}
