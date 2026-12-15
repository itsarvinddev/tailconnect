package remoteunlock

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/input"
)

// processBridge transports bounded JSON records to the bundled signed XPC
// client. Stdout is a protocol stream; diagnostic stderr is never forwarded.
type processBridge struct {
	path         string
	gateOnce     sync.Once
	gate         chan struct{}
	mu           sync.Mutex
	cmd          *exec.Cmd
	stdin        io.WriteCloser
	readerDone   chan struct{}
	pending      map[uint64]chan response
	next         uint64
	handler      func(capture.VideoFrame)
	onDisconnect func()
	frames       chan capture.VideoFrame
	closed       bool
	done         chan struct{}
}

func (p *processBridge) startLocked() error {
	if p.closed {
		return errors.New("unlock bridge closed")
	}
	if p.cmd != nil {
		return nil
	}
	info, err := os.Lstat(p.path)
	if err != nil {
		return fmt.Errorf("bundled unlock client unavailable: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode()&0022 != 0 {
		return errors.New("unlock client must be a regular executable without group/other write access")
	}
	cmd := exec.Command(p.path, "--bridge")
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		_ = in.Close()
		_ = out.Close()
		return err
	}
	readerDone := make(chan struct{})
	p.cmd = cmd
	p.stdin = in
	p.readerDone = readerDone
	pending := make(map[uint64]chan response)
	p.pending = pending
	if p.frames == nil {
		p.frames = make(chan capture.VideoFrame, 2)
		p.done = make(chan struct{})
		go p.deliver()
	}
	go p.read(cmd, out, pending, readerDone)
	return nil
}
func (p *processBridge) deliver() {
	for {
		select {
		case <-p.done:
			return
		case frame := <-p.frames:
			p.mu.Lock()
			fn := p.handler
			p.mu.Unlock()
			if fn != nil {
				fn(frame)
			}
		}
	}
}
func (p *processBridge) read(cmd *exec.Cmd, out io.ReadCloser, pending map[uint64]chan response, readerDone chan struct{}) {
	defer close(readerDone)
	scanner := bufio.NewScanner(out)
	scanner.Buffer(make([]byte, 65536), 12*1024*1024)
readFrames:
	for scanner.Scan() {
		var envelope struct {
			response
			Frame      []byte `json:"frame"`
			KeyFrame   bool   `json:"keyframe"`
			DurationNS int64  `json:"duration_ns"`
			DisplayID  string `json:"display_id"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &envelope); err != nil {
			var header struct {
				ID uint64 `json:"id"`
			}
			if json.Unmarshal(scanner.Bytes(), &header) == nil && header.ID != 0 {
				p.mu.Lock()
				ch := pending[header.ID]
				delete(pending, header.ID)
				p.mu.Unlock()
				if ch != nil {
					ch <- response{ID: header.ID, Error: fmt.Sprintf("invalid helper response: %v", err)}
				}
			}
			continue
		}
		if len(envelope.Frame) > 0 {
			if len(envelope.Frame) > 8*1024*1024 || envelope.DurationNS <= 0 || envelope.DurationNS > int64(time.Second) {
				continue
			}
			frame := capture.VideoFrame{Codec: "h264", Data: envelope.Frame, KeyFrame: envelope.KeyFrame, Duration: time.Duration(envelope.DurationNS), Timestamp: time.Now(), DisplayID: envelope.DisplayID}
			select {
			case p.frames <- frame:
			case <-p.done:
				break readFrames
			}
			continue
		}
		p.mu.Lock()
		ch := pending[envelope.ID]
		delete(pending, envelope.ID)
		p.mu.Unlock()
		if ch != nil {
			ch <- envelope.response
		}
	}
	_ = out.Close()
	_ = cmd.Wait()
	p.mu.Lock()
	wasCurrent := p.cmd == cmd
	if wasCurrent {
		p.cmd = nil
		p.stdin = nil
	}
	for id, ch := range pending {
		ch <- response{ID: id, Error: "unlock client disconnected"}
		delete(pending, id)
	}
	onDisconnect := p.onDisconnect
	p.mu.Unlock()
	if wasCurrent && onDisconnect != nil {
		onDisconnect()
	}
}
func (p *processBridge) teardownCmd(activeCmd *exec.Cmd, pending map[uint64]chan response, reqID uint64) {
	p.mu.Lock()
	delete(pending, reqID)
	wasCurrent := p.cmd == activeCmd
	if wasCurrent {
		if p.stdin != nil {
			_ = p.stdin.Close()
		}
		if activeCmd != nil && activeCmd.Process != nil {
			_ = activeCmd.Process.Kill()
		}
		p.cmd = nil
		p.stdin = nil
	}
	onDisconnect := p.onDisconnect
	p.mu.Unlock()
	if wasCurrent && onDisconnect != nil {
		onDisconnect()
	}
}
func (p *processBridge) Call(ctx context.Context, r request) (response, error) {
	p.gateOnce.Do(func() { p.gate = make(chan struct{}, 1); p.gate <- struct{}{} })
	select {
	case <-r.withdrawn:
		return response{}, input.ErrPermissionDenied
	case <-p.gate:
		defer func() { p.gate <- struct{}{} }()
	case <-ctx.Done():
		// Never kill the shared lease-owning child process just because a queued
		// caller gave up waiting for the gate.
		return response{}, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return response{}, err
	}
	p.mu.Lock()
	var prevDone chan struct{}
	if p.cmd == nil && p.readerDone != nil {
		prevDone = p.readerDone
	}
	p.mu.Unlock()
	if prevDone != nil {
		select {
		case <-r.withdrawn:
			return response{}, input.ErrPermissionDenied
		case <-prevDone:
		case <-ctx.Done():
			return response{}, ctx.Err()
		}
	}
	p.mu.Lock()
	if err := p.startLocked(); err != nil {
		p.mu.Unlock()
		return response{}, err
	}
	p.next++
	r.ID = p.next
	ch := make(chan response, 1)
	pending := p.pending
	pending[r.ID] = ch
	in := p.stdin
	activeCmd := p.cmd
	p.mu.Unlock()
	const cancelDrainGrace = 250 * time.Millisecond
	writeDone := make(chan struct{})
	stopWriteCancel := context.AfterFunc(ctx, func() {
		timer := time.NewTimer(cancelDrainGrace)
		defer timer.Stop()
		select {
		case <-writeDone:
		case <-timer.C:
			p.mu.Lock()
			if p.cmd == activeCmd && activeCmd != nil && activeCmd.Process != nil {
				_ = activeCmd.Process.Kill()
			}
			p.mu.Unlock()
		}
	})
	data, err := json.Marshal(r)
	if err == nil {
		data = append(data, '\n')
		// Either side of the gate can be ready simultaneously. Check
		// the original grant again at the serialized write, including
		// after process startup and encoding. No command was sent yet,
		// so do not tear down the shared bridge on withdrawal.
		select {
		case <-r.withdrawn:
			close(writeDone)
			stopWriteCancel()
			p.mu.Lock()
			delete(pending, r.ID)
			p.mu.Unlock()
			return response{}, input.ErrPermissionDenied
		default:
			_, err = in.Write(data)
		}
	}
	close(writeDone)
	stopWriteCancel()
	if err != nil {
		p.teardownCmd(activeCmd, pending, r.ID)
		return response{}, err
	}
	select {
	case out := <-ch:
		return out, nil
	case <-ctx.Done():
		// Allow a brief grace window for an in-flight fast RPC to drain its reply
		// so transient caller cancellations never kill a live XPC lease, while
		// genuinely stalled helpers are still killed promptly.
		grace := time.NewTimer(cancelDrainGrace)
		defer grace.Stop()
		select {
		case <-ch:
			return response{}, ctx.Err()
		case <-grace.C:
			p.teardownCmd(activeCmd, pending, r.ID)
			return response{}, ctx.Err()
		}
	}
}
func (p *processBridge) SetFrameHandler(fn func(capture.VideoFrame)) {
	p.mu.Lock()
	p.handler = fn
	p.mu.Unlock()
}
func (p *processBridge) SetDisconnectHandler(fn func()) {
	p.mu.Lock()
	p.onDisconnect = fn
	p.mu.Unlock()
}
func (p *processBridge) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	p.closed = true
	if p.done != nil {
		close(p.done)
	}
	p.handler = nil
	if p.stdin != nil {
		_ = p.stdin.Close()
	}
	if p.cmd != nil && p.cmd.Process != nil {
		return p.cmd.Process.Kill()
	}
	return nil
}
