package remoteunlock

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"testing"

	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

type queuedInputBridge struct {
	*fakeBridge
	writer  *processBridge
	entered chan struct{}
}

func (b *queuedInputBridge) Call(ctx context.Context, r request) (response, error) {
	if r.Operation != "input" {
		return b.fakeBridge.Call(ctx, r)
	}
	close(b.entered)
	return b.writer.Call(ctx, r)
}

func TestWithdrawQueuedHelperInput(t *testing.T) {
	for _, withdraw := range []func(*input.PermissionGuard){
		func(g *input.PermissionGuard) { g.Revoke("peer") },
		func(g *input.PermissionGuard) { g.DropLockedGrant("peer") },
		func(g *input.PermissionGuard) { g.SetRemoteUnlock(false) },
		func(g *input.PermissionGuard) { _ = g.PanicRevoke(t.Context(), nil) },
	} {
		g := ownDeviceGuard("peer", true)
		p := &processBridge{}
		// A previous RPC holds the serialized writer until after withdrawal.
		p.gateOnce.Do(func() { p.gate = make(chan struct{}, 1) })
		b := &queuedInputBridge{&fakeBridge{status: lockedStatus()}, p, make(chan struct{})}
		m := &Manager{rpc: b}
		defer m.Close()
		if err := m.AcquireMode(t.Context(), ModeFull); err != nil {
			t.Fatal(err)
		}
		m.Status(t.Context())
		gi := input.NewGuardedInjector(g, m.WrapInjector(&fakeInjector{}))
		done := make(chan error, 1)
		go func() {
			done <- gi.InjectForPeer(t.Context(), "peer", protocol.InputEvent{Kind: protocol.InputMouseMove})
		}()
		select {
		case <-b.entered:
		case <-done:
			t.Fatal("event did not reach the queue")
		}
		withdraw(g)
		g.Grant("peer")
		if err := <-done; !errors.Is(err, input.ErrPermissionDenied) {
			t.Fatal("queued command survived withdrawal")
		}
	}
}

type revokeDuringEncode func()

func (f revokeDuringEncode) MarshalJSON() ([]byte, error) { f(); return []byte("null"), nil }

type unexpectedWrite struct{ called bool }

func (w *unexpectedWrite) Write([]byte) (int, error) { w.called = true; return 0, io.ErrClosedPipe }
func (*unexpectedWrite) Close() error                { return nil }

func TestWithdrawAtSerializedWrite(t *testing.T) {
	g := ownDeviceGuard("peer", true)
	w := &unexpectedWrite{}
	p := &processBridge{cmd: &exec.Cmd{}, stdin: w, pending: make(map[uint64]chan response)}
	_, err := p.Call(t.Context(), request{Operation: "input", withdrawn: g.GrantDone("peer"), Event: map[string]any{
		"test": revokeDuringEncode(func() { g.Revoke("peer"); g.Grant("peer") }),
	}})
	if !errors.Is(err, input.ErrPermissionDenied) || w.called || len(p.pending) != 0 || p.cmd == nil {
		t.Fatal("withdrawn command reached the writer or disturbed the shared bridge")
	}
}
