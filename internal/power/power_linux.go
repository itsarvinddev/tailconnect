//go:build linux

package power

import (
	"context"
	"os/exec"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

// dbusInhibitor holds the file descriptor returned by logind's Inhibit method.
// logind releases the inhibit as soon as the descriptor closes, so the
// descriptor's lifetime is the inhibit's lifetime.
type dbusInhibitor struct {
	conn   *dbus.Conn
	fd     dbus.UnixFD
	once   sync.Once
	reason string
}

func (d *dbusInhibitor) Backend() string { return "logind-inhibit" }

func (d *dbusInhibitor) Release() error {
	var err error
	d.once.Do(func() {
		if d.conn != nil {
			err = d.conn.Close()
		}
	})
	return err
}

// systemdInhibitor keeps the child process alive; killing it releases the
// inhibit. Used when logind is not reachable over D-Bus.
type systemdInhibitor struct {
	cmd  *exec.Cmd
	once sync.Once
}

func (s *systemdInhibitor) Backend() string { return "systemd-inhibit" }

func (s *systemdInhibitor) Release() error {
	var err error
	s.once.Do(func() {
		if s.cmd == nil || s.cmd.Process == nil {
			return
		}
		if killErr := s.cmd.Process.Kill(); killErr != nil {
			err = killErr
		}
		_ = s.cmd.Wait()
	})
	return err
}

func platformSupported() bool { return true }

func platformInhibit(ctx context.Context, reason string) (Inhibitor, error) {
	if reason == "" {
		reason = "Active TailAssist remote desktop session"
	}

	// Preferred path: logind's Inhibit over the system bus. It covers both
	// idle and suspend and does not need a child process.
	conn, err := dbus.SystemBusPrivate()
	if err == nil {
		if authErr := conn.Auth(nil); authErr == nil {
			if helloErr := conn.Hello(); helloErr == nil {
				obj := conn.Object("org.freedesktop.login1", dbus.ObjectPath("/org/freedesktop/login1"))
				var fd dbus.UnixFD
				call := obj.Call(
					"org.freedesktop.login1.Manager.Inhibit",
					0,
					"idle:sleep",
					"TailAssist",
					reason,
					"block",
				)
				if call.Err == nil {
					if storeErr := call.Store(&fd); storeErr == nil {
						return &dbusInhibitor{conn: conn, fd: fd, reason: reason}, nil
					}
				}
			}
		}
		_ = conn.Close()
	}

	// Fallback: the systemd-inhibit wrapper, which blocks for as long as the
	// child runs.
	bin, lookErr := exec.LookPath("systemd-inhibit")
	if lookErr != nil {
		return nil, ErrUnsupported
	}
	cmd := exec.Command(
		bin,
		"--what=idle:sleep",
		"--who=TailAssist",
		"--why="+reason,
		"--mode=block",
		"sleep", "infinity",
	)
	if startErr := cmd.Start(); startErr != nil {
		return nil, startErr
	}
	return &systemdInhibitor{cmd: cmd}, nil
}

func platformWakeDisplay(ctx context.Context) error {
	// Try the freedesktop screensaver interface first: it resets the idle
	// timer on GNOME, KDE, and most wlroots compositors.
	if conn, err := dbus.SessionBusPrivate(); err == nil {
		defer func() { _ = conn.Close() }()
		if authErr := conn.Auth(nil); authErr == nil {
			if helloErr := conn.Hello(); helloErr == nil {
				for _, target := range []struct{ name, path string }{
					{"org.freedesktop.ScreenSaver", "/org/freedesktop/ScreenSaver"},
					{"org.gnome.ScreenSaver", "/org/gnome/ScreenSaver"},
				} {
					obj := conn.Object(target.name, dbus.ObjectPath(target.path))
					if call := obj.Call(target.name+".SimulateUserActivity", 0); call.Err == nil {
						return nil
					}
				}
			}
		}
	}

	// X11 fallback: force the DPMS monitor back on.
	if bin, err := exec.LookPath("xset"); err == nil {
		wakeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if err := exec.CommandContext(wakeCtx, bin, "dpms", "force", "on").Run(); err == nil {
			return nil
		}
	}
	return ErrUnsupported
}
