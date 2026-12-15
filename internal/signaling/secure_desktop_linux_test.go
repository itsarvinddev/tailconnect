//go:build linux

package signaling

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/sessionenv"
)

func TestLinuxSignInRequiresCurrentConsoleAndRenewal(t *testing.T) {
	for _, kind := range []string{"x11", "wayland"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			console := sessionenv.Console{SessionID: "A", Type: kind}
			var fail error
			d := &linuxSecureDesktop{injector: &spyInjector{}, probe: func(context.Context) (sessionenv.Console, error) { return console, fail }}
			if st := d.status(ctx); !st.Supported || !st.Ready || st.Installed || st.ConsoleSession != consoleDesktop {
				t.Fatalf("unexpected desktop %+v", st)
			}
			if d.acquire(ctx, lockModePointer) == nil || d.fullLease() {
				t.Fatal("accepted pointer-only lease")
			}
			console.Locked = true
			if err := d.acquire(ctx, lockModeFull); err != nil {
				t.Fatal(err)
			}
			if st := d.status(ctx); !st.Active || st.ConsoleSession != consoleLocked || st.LockedControl != "full" || d.desktopCursorAllowed(ctx) {
				t.Fatalf("unexpected lock state %+v", st)
			}
			d.until = time.Now().Add(-time.Second)
			if d.fullLease() {
				t.Fatal("lease never expired")
			}
			if err := d.acquire(ctx, lockModeFull); err != nil {
				t.Fatal(err)
			}
			fail = errors.New("session unavailable")
			if st := d.status(ctx); st.Ready || st.Active || st.ConsoleSession != consoleUnknown || d.fullLease() {
				t.Fatalf("trusted failed probe %+v", st)
			}
			fail = nil
			console.SessionID = "B"
			if d.acquire(ctx, lockModeFull) == nil || d.fullLease() {
				t.Fatal("grant followed a console change")
			}
		})
	}
}

func TestLinuxSignInWiring(t *testing.T) {
	for _, kind := range []string{"wayland", "x11"} {
		t.Run(kind, func(t *testing.T) {
			cap := &fakeCapturer{}
			inj := &spyInjector{}
			s := NewServer(ServerConfig{EnableSecureDesktop: true, Capturer: cap, Injector: inj, SettingsDir: t.TempDir()})
			defer s.Close()
			d := s.secureDesktop.(*linuxSecureDesktop)
			var locked atomic.Bool
			d.mu.Lock()
			d.probe = func(context.Context) (sessionenv.Console, error) {
				return sessionenv.Console{SessionID: "A", Type: kind, Locked: locked.Load()}, nil
			}
			d.mu.Unlock()
			room, peer := approvedController(t, s)
			s.inputGuard.GrantOwnDevice(peer)
			if code, st := postSecureDesktop(t, s, "unlock_on"); code != 200 || !st.RemoteUnlockEnabled || !st.Ready {
				t.Fatalf("unable to enable: %d %+v", code, st)
			}
			if err := s.startCapture(protocol.StartCaptureRequest{RoomID: room, TargetFPS: 30}, false); err != nil {
				t.Fatal(err)
			}
			opts, _ := cap.lastStart()
			if !opts.RequireFreshFrames {
				t.Fatal("started a repeating stream")
			}
			locked.Store(true)
			s.refreshSecureDesktopLease()
			key := protocol.InputEvent{Kind: protocol.InputKeyDown, HIDCode: 4}
			for _, source := range []capture.SignInSource{capture.OrdinarySource, capture.X11Console, capture.WaylandLive, capture.WindowsSecureDesktop} {
				opts.OnVideoFrame(capture.VideoFrame{SignInSource: source, Data: []byte{1}})
				want := kind == "x11" && source == capture.X11Console || kind == "wayland" && source == capture.WaylandLive
				err := s.guardedInput.InjectForPeer(t.Context(), peer, key)
				if (err == nil) != want {
					t.Fatalf("source %d should allow input=%v: %v", source, want, err)
				}
			}
			if calls, _ := inj.Snapshot(); calls != 1 {
				t.Fatalf("delivered %d keys to fake console", calls)
			}
		})
	}
}
