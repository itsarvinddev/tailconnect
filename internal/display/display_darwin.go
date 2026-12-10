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
)

type darwinBackend struct {
	path string
	cmd  *exec.Cmd
	in   io.WriteCloser
	out  *bufio.Reader
}

func newBackend() backend {
	exe, err := os.Executable()
	if err != nil {
		return &unsupportedBackend{"coregraphics", "The native display helper is unavailable."}
	}
	path := filepath.Join(filepath.Dir(exe), "tailassist-display")
	if stat, err := os.Stat(path); err != nil || stat.IsDir() {
		return &unsupportedBackend{"coregraphics", "Install the macOS app bundle with its native display helper to manage displays."}
	}
	return &darwinBackend{path: path}
}
func (b *darwinBackend) start() error {
	if b.cmd != nil {
		return nil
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
	b.cmd = cmd
	b.in = in
	b.out = bufio.NewReader(io.LimitReader(out, 64*1024*1024))
	return nil
}
func (b *darwinBackend) call(ctx context.Context, action, id string, mode Mode, target any) error {
	if err := b.start(); err != nil {
		return err
	}
	request := struct {
		Action string `json:"action"`
		ID     string `json:"id,omitempty"`
		Mode   Mode   `json:"mode"`
	}{action, id, mode}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	type reply struct {
		Data  json.RawMessage `json:"data"`
		Error string          `json:"error,omitempty"`
	}
	type result struct {
		reply reply
		err   error
	}
	done := make(chan result, 1)
	in, out := b.in, b.out
	go func() {
		err := json.NewEncoder(in).Encode(request)
		if err != nil {
			done <- result{err: err}
			return
		}
		line, err := out.ReadBytes('\n')
		if err != nil {
			done <- result{err: err}
			return
		}
		var r reply
		err = json.Unmarshal(line, &r)
		done <- result{r, err}
	}()
	select {
	case <-ctx.Done():
		_ = b.close()
		return ctx.Err()
	case r := <-done:
		if r.err != nil {
			_ = b.close()
			return fmt.Errorf("native display helper: %w", r.err)
		}
		if r.reply.Error != "" {
			return fmt.Errorf("native display helper: %s", r.reply.Error)
		}
		if target != nil {
			return json.Unmarshal(r.reply.Data, target)
		}
		return nil
	}
}
func (b *darwinBackend) status(ctx context.Context) (Status, error) {
	var s Status
	err := b.call(ctx, "status", "", Mode{}, &s)
	return s, err
}
func (b *darwinBackend) create(ctx context.Context, m Mode) (Display, error) {
	var d Display
	err := b.call(ctx, "create", "", m, &d)
	return d, err
}
func (b *darwinBackend) remove(ctx context.Context, id string) error {
	return b.call(ctx, "remove", id, Mode{}, nil)
}
func (b *darwinBackend) setMode(ctx context.Context, id string, m Mode) error {
	return b.call(ctx, "mode", id, m, nil)
}
func (b *darwinBackend) close() error {
	if b.cmd == nil {
		return nil
	}
	cmd := b.cmd
	b.cmd = nil
	_ = b.in.Close()
	_ = cmd.Process.Kill()
	return cmd.Wait()
}
