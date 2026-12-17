package input

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

type nativeBackend interface {
	Injector
	UnicodeTextInjector
	Prober
	drainWheelAccum() (float64, float64)
}
type serviceBackend interface {
	Active() bool
	Inject(context.Context, protocol.InputEvent) error
}

type inputBackend uint8

const (
	inputBackendNone inputBackend = iota
	inputBackendNative
	inputBackendService
)

type serviceInjector struct {
	native      nativeBackend
	client      serviceBackend
	secure      func() bool
	mu          sync.Mutex
	lastBackend inputBackend
}

func (i *serviceInjector) BackendName() string   { return i.native.BackendName() }
func (i *serviceInjector) Probe() (bool, string) { return i.native.Probe() }
func (i *serviceInjector) getLastBackend() inputBackend {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.lastBackend
}
func (i *serviceInjector) setLastBackend(b inputBackend) {
	i.mu.Lock()
	i.lastBackend = b
	i.mu.Unlock()
}
func (i *serviceInjector) Inject(ctx context.Context, ev protocol.InputEvent) error {
	_, err := i.InjectForAuthorizedPeer(ctx, nil, "", ev, ev)
	return err
}

func (i *serviceInjector) InjectText(ctx context.Context, text string) error {
	return i.Inject(ctx, protocol.InputEvent{Kind: protocol.InputTypeText, Text: text})
}

func (i *serviceInjector) InjectForAuthorizedPeer(ctx context.Context, guard *PermissionGuard, peerID string, ev, _ protocol.InputEvent) (bool, error) {
	var done <-chan struct{}
	if guard != nil {
		done = guard.GrantDone(peerID)
		if done == nil {
			return false, ErrPermissionDenied
		}
	}
	allowed := func() bool {
		return guard != nil && SecureDesktopEventAllowed(guard.CanUnlock(peerID), ev) && guard.GrantDone(peerID) == done
	}
	if ev.Kind == protocol.InputReleaseAll {
		if guard == nil {
			return false, i.native.ReleaseAll(ctx)
		}
		return false, i.ReleaseAll(ctx)
	}
	prev := i.getLastBackend()
	secure := i.secure()
	active := i.client.Active()
	service := secure || (active && ev.Kind == protocol.InputMouseWheel && prev == inputBackendService && guard != nil)
	if !service {
		var err error
		if ev.Kind == protocol.InputTypeText {
			err = i.native.InjectText(ctx, ev.Text)
		} else {
			err = i.native.Inject(ctx, ev)
		}
		if err == nil {
			if prev == inputBackendService && active && guard != nil {
				_ = i.client.Inject(ctx, protocol.InputEvent{Kind: protocol.InputReleaseAll})
			}
			i.setLastBackend(inputBackendNative)
			return false, nil
		}
		if !i.client.Active() {
			return false, err
		}
	}
	if !allowed() || !i.client.Active() {
		return false, ErrPermissionDenied
	}
	if prev == inputBackendNative || !service {
		if ev.Kind == protocol.InputMouseWheel {
			dx, dy := i.native.drainWheelAccum()
			ev.DeltaX += dx
			ev.DeltaY += dy
		}
		_ = i.native.ReleaseAll(ctx)
	}
	i.setLastBackend(inputBackendService)
	send := func(stroke protocol.InputEvent) error {
		if ctx.Err() != nil || !allowed() {
			return ErrPermissionDenied
		}
		return i.client.Inject(ctx, stroke)
	}
	if ev.Kind == protocol.InputTypeText {
		for n, stroke := range TextToKeyEvents(ev.Text) {
			if err := send(stroke); err != nil {
				if n > 0 {
					i.releaseServiceKeys(ctx)
				}
				return false, err
			}
		}
		return false, nil
	}
	return false, send(ev)
}

func (i *serviceInjector) releaseServiceKeys(ctx context.Context) {
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_ = i.client.Inject(releaseCtx, protocol.InputEvent{Kind: protocol.InputReleaseAll})
}

func (i *serviceInjector) ReleaseAll(ctx context.Context) error {
	i.setLastBackend(inputBackendNone)
	nativeErr := i.native.ReleaseAll(ctx)
	if i.client.Active() {
		return errors.Join(nativeErr, i.client.Inject(ctx, protocol.InputEvent{Kind: protocol.InputReleaseAll}))
	}
	return nativeErr
}
