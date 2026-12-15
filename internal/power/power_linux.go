//go:build linux

package power

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
)

// dbusInhibitor holds the pipe file descriptor returned by logind's Inhibit
// method. logind releases the inhibit as soon as the pipe closes, so the file's
// lifetime is the inhibit's lifetime (the D-Bus connection is closed right
// after acquiring the descriptor).
type dbusInhibitor struct {
	file   *os.File
	once   sync.Once
	reason string
}

func (d *dbusInhibitor) Backend() string { return "logind-inhibit" }

func (d *dbusInhibitor) Release() error {
	if d == nil {
		return nil
	}
	var err error
	d.once.Do(func() {
		if d.file != nil {
			err = d.file.Close()
			d.file = nil
		}
	})
	return err
}

// systemdInhibitor keeps the child process alive; killing its process group
// releases the inhibit without orphaning `sleep infinity`. Used when logind is
// not reachable over D-Bus.
type systemdInhibitor struct {
	cmd  *exec.Cmd
	once sync.Once
}

func (s *systemdInhibitor) Backend() string { return "systemd-inhibit" }

func (s *systemdInhibitor) Release() error {
	if s == nil {
		return nil
	}
	var err error
	s.once.Do(func() {
		if s.cmd == nil || s.cmd.Process == nil {
			return
		}
		pid := s.cmd.Process.Pid
		waitDone := make(chan error, 1)
		go func() {
			waitDone <- s.cmd.Wait()
		}()
		if termErr := syscall.Kill(-pid, syscall.SIGTERM); termErr != nil && !errors.Is(termErr, syscall.ESRCH) {
			err = termErr
		}
		select {
		case <-waitDone:
			// Also SIGKILL the process group in case a child (e.g. sleep infinity)
			// outlived the leader on SIGTERM.
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		case <-time.After(500 * time.Millisecond):
			if killErr := syscall.Kill(-pid, syscall.SIGKILL); killErr != nil && !errors.Is(killErr, syscall.ESRCH) && err == nil {
				err = killErr
			}
			<-waitDone
		}
	})
	return err
}

func platformSupported() bool { return true }

func platformInhibit(ctx context.Context, reason string) (Inhibitor, error) {
	if reason == "" {
		reason = "Active TailConnect remote desktop session"
	}

	// Preferred path: logind's Inhibit over the system bus. It covers both
	// idle and suspend and does not need a child process.
	conn, err := dbus.SystemBusPrivate()
	if err == nil {
		var inhibitFile *os.File
		if authErr := conn.Auth(nil); authErr == nil {
			if helloErr := conn.Hello(); helloErr == nil {
				obj := conn.Object("org.freedesktop.login1", dbus.ObjectPath("/org/freedesktop/login1"))
				var fd dbus.UnixFD
				call := obj.CallWithContext(ctx,
					"org.freedesktop.login1.Manager.Inhibit",
					0,
					"idle:sleep",
					"TailConnect",
					reason,
					"block",
				)
				if call.Err == nil {
					if storeErr := call.Store(&fd); storeErr == nil {
						inhibitFile = os.NewFile(uintptr(fd), "logind-inhibit")
					}
				}
			}
		}
		// logind holds the inhibit lock on the pipe FD alone; close the private
		// system D-Bus connection immediately.
		_ = conn.Close()
		if inhibitFile != nil {
			return &dbusInhibitor{file: inhibitFile, reason: reason}, nil
		}
	}

	// Fallback: the systemd-inhibit wrapper, which blocks for as long as the
	// child runs. Place it in its own process group so Release kills both
	// systemd-inhibit and its child `sleep infinity`.
	bin, lookErr := exec.LookPath("systemd-inhibit")
	if lookErr != nil {
		return nil, ErrUnsupported
	}
	cmd := exec.Command(
		bin,
		"--what=idle:sleep",
		"--who=TailConnect",
		"--why="+reason,
		"--mode=block",
		"sleep", "infinity",
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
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
					if call := obj.CallWithContext(ctx, target.name+".SimulateUserActivity", 0); call.Err == nil {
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
