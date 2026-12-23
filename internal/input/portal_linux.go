//go:build linux

package input

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

const (
	portalDest               = "org.freedesktop.portal.Desktop"
	portalObjectPath         = dbus.ObjectPath("/org/freedesktop/portal/desktop")
	portalRemoteDesktopIface = "org.freedesktop.portal.RemoteDesktop"

	portalDeviceKeyboard uint32 = 1
	portalDevicePointer  uint32 = 2
	portalAxisVertical   uint32 = 0
	portalAxisHorizontal uint32 = 1
)

type WaylandPortalTarget struct {
	Conn          *dbus.Conn
	SessionHandle dbus.ObjectPath
	StreamNodeID  uint32
	StreamWidth   int
	StreamHeight  int
	Devices       uint32
}

var (
	waylandPortalMu     sync.RWMutex
	waylandPortalTarget *WaylandPortalTarget

	portalAvailMu      sync.Mutex
	portalAvailChecked time.Time
	portalAvailCached  bool
)

func UinputAccessible() bool {
	f, err := os.OpenFile(uinputPath, os.O_WRONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

func SetWaylandPortalSession(target *WaylandPortalTarget) {
	waylandPortalMu.Lock()
	waylandPortalTarget = target
	waylandPortalMu.Unlock()
}

func ClearWaylandPortalSession(target *WaylandPortalTarget) {
	waylandPortalMu.Lock()
	if target == nil || waylandPortalTarget == target {
		waylandPortalTarget = nil
	}
	waylandPortalMu.Unlock()
}

func activeWaylandPortalSession() *WaylandPortalTarget {
	waylandPortalMu.RLock()
	t := waylandPortalTarget
	waylandPortalMu.RUnlock()
	if t == nil || t.Conn == nil || !t.Conn.Connected() || t.SessionHandle == "" {
		return nil
	}
	return t
}

func PortalRemoteDesktopAvailable(ctx context.Context) bool {
	if strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) == "" {
		return false
	}
	portalAvailMu.Lock()
	if !portalAvailChecked.IsZero() && time.Since(portalAvailChecked) < 10*time.Second {
		cached := portalAvailCached
		portalAvailMu.Unlock()
		return cached
	}
	portalAvailMu.Unlock()

	avail := probeRemoteDesktopPortal(ctx)
	portalAvailMu.Lock()
	portalAvailChecked = time.Now()
	portalAvailCached = avail
	portalAvailMu.Unlock()
	return avail
}

func probeRemoteDesktopPortal(ctx context.Context) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	pCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	conn, err := dbus.SessionBusPrivate()
	if err != nil {
		return false
	}
	defer func() { _ = conn.Close() }()
	if conn.Auth(nil) != nil || conn.Hello() != nil {
		return false
	}
	var val dbus.Variant
	err = conn.Object(portalDest, portalObjectPath).CallWithContext(
		pCtx,
		"org.freedesktop.DBus.Properties.Get",
		0,
		portalRemoteDesktopIface,
		"AvailableDeviceTypes",
	).Store(&val)
	if err != nil {
		return false
	}
	avail, _ := val.Value().(uint32)
	return avail&(portalDeviceKeyboard|portalDevicePointer) == (portalDeviceKeyboard | portalDevicePointer)
}

func (i *LinuxInjector) injectViaPortalLocked(ctx context.Context, target *WaylandPortalTarget, ev protocol.InputEvent) error {
	if target == nil || target.Conn == nil || !target.Conn.Connected() || target.SessionHandle == "" {
		return fmtPortalUnavailableError()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	obj := target.Conn.Object(portalDest, portalObjectPath)
	opts := map[string]dbus.Variant{}

	switch ev.Kind {
	case protocol.InputMouseMove:
		if target.StreamNodeID == 0 {
			return nil
		}
		x, y := portalPointerCoords(ev.X, ev.Y, target.StreamWidth, target.StreamHeight)
		return obj.CallWithContext(
			ctx,
			portalRemoteDesktopIface+".NotifyPointerMotionAbsolute",
			0,
			target.SessionHandle,
			opts,
			target.StreamNodeID,
			x,
			y,
		).Err

	case protocol.InputMouseButton:
		if (ev.X > 0 || ev.Y > 0) && target.StreamNodeID != 0 {
			x, y := portalPointerCoords(ev.X, ev.Y, target.StreamWidth, target.StreamHeight)
			_ = obj.CallWithContext(
				ctx,
				portalRemoteDesktopIface+".NotifyPointerMotionAbsolute",
				0,
				target.SessionHandle,
				opts,
				target.StreamNodeID,
				x,
				y,
			).Err
		}
		btn := linuxButtonCode(ev.Button)
		var state uint32
		if ev.Pressed {
			state = 1
			i.pressedButtons[btn] = struct{}{}
		} else {
			delete(i.pressedButtons, btn)
		}
		return obj.CallWithContext(
			ctx,
			portalRemoteDesktopIface+".NotifyPointerButton",
			0,
			target.SessionHandle,
			opts,
			int32(btn),
			state,
		).Err

	case protocol.InputMouseWheel:
		now := time.Now()
		if !i.lastWheelAt.IsZero() && now.Sub(i.lastWheelAt) > linuxWheelIdleReset {
			i.wheelAccumX = 0
			i.wheelAccumY = 0
		}
		i.lastWheelAt = now
		if ev.DeltaY != 0 {
			steps, rem := accumulatePortalWheel(i.wheelAccumY, ev.DeltaY)
			i.wheelAccumY = rem
			if steps != 0 {
				if err := obj.CallWithContext(
					ctx,
					portalRemoteDesktopIface+".NotifyPointerAxisDiscrete",
					0,
					target.SessionHandle,
					opts,
					portalAxisVertical,
					steps,
				).Err; err != nil {
					return err
				}
			} else if err := obj.CallWithContext(
				ctx,
				portalRemoteDesktopIface+".NotifyPointerAxis",
				0,
				target.SessionHandle,
				opts,
				0.0,
				ev.DeltaY/10.0,
			).Err; err != nil {
				return err
			}
		}
		if ev.DeltaX != 0 {
			steps, rem := accumulatePortalWheel(i.wheelAccumX, ev.DeltaX)
			i.wheelAccumX = rem
			if steps != 0 {
				if err := obj.CallWithContext(
					ctx,
					portalRemoteDesktopIface+".NotifyPointerAxisDiscrete",
					0,
					target.SessionHandle,
					opts,
					portalAxisHorizontal,
					steps,
				).Err; err != nil {
					return err
				}
			} else if err := obj.CallWithContext(
				ctx,
				portalRemoteDesktopIface+".NotifyPointerAxis",
				0,
				target.SessionHandle,
				opts,
				ev.DeltaX/10.0,
				0.0,
			).Err; err != nil {
				return err
			}
		}
		return nil

	case protocol.InputKeyDown, protocol.InputKeyUp:
		code, ok := HIDToLinuxEvdev(ev.HIDCode)
		if !ok {
			return nil
		}
		isMod := isLinuxModifierCode(code)
		if ev.Kind == protocol.InputKeyDown {
			if !isMod && len(ev.Modifiers) > 0 {
				for _, modEv := range i.ensureSyntheticModifiersLocked(ev.Modifiers) {
					if err := obj.CallWithContext(
						ctx,
						portalRemoteDesktopIface+".NotifyKeyboardKeycode",
						0,
						target.SessionHandle,
						opts,
						int32(modEv.code),
						uint32(1),
					).Err; err != nil {
						return err
					}
				}
			}
			i.pressedKeys[code] = struct{}{}
			delete(i.syntheticMods, code)
			return obj.CallWithContext(
				ctx,
				portalRemoteDesktopIface+".NotifyKeyboardKeycode",
				0,
				target.SessionHandle,
				opts,
				int32(code),
				uint32(1),
			).Err
		}
		delete(i.pressedKeys, code)
		delete(i.syntheticMods, code)
		err := obj.CallWithContext(
			ctx,
			portalRemoteDesktopIface+".NotifyKeyboardKeycode",
			0,
			target.SessionHandle,
			opts,
			int32(code),
			uint32(0),
		).Err
		if !isMod && len(i.syntheticMods) > 0 {
			for _, relEv := range i.releaseSyntheticModifiersLocked(ev.Modifiers) {
				_ = obj.CallWithContext(
					ctx,
					portalRemoteDesktopIface+".NotifyKeyboardKeycode",
					0,
					target.SessionHandle,
					opts,
					int32(relEv.code),
					uint32(0),
				).Err
			}
		}
		return err
	}
	return nil
}

func (i *LinuxInjector) releasePortalLocked(target *WaylandPortalTarget) {
	if target == nil || target.Conn == nil || !target.Conn.Connected() || target.SessionHandle == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	obj := target.Conn.Object(portalDest, portalObjectPath)
	opts := map[string]dbus.Variant{}
	for code := range i.pressedKeys {
		_ = obj.CallWithContext(ctx, portalRemoteDesktopIface+".NotifyKeyboardKeycode", 0, target.SessionHandle, opts, int32(code), uint32(0)).Err
	}
	for btn := range i.pressedButtons {
		_ = obj.CallWithContext(ctx, portalRemoteDesktopIface+".NotifyPointerButton", 0, target.SessionHandle, opts, int32(btn), uint32(0)).Err
	}
}

func fmtPortalUnavailableError() error {
	return errors.Join(ErrNotImplemented, errors.New("start Wayland screen sharing to activate RemoteDesktop portal input, or install the TailConnect package to enable /dev/uinput"))
}
