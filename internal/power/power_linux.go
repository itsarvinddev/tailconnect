//go:build linux

package power

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
)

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
			// systemd-inhibit child processes such as sleep infinity can outlive the leader on SIGTERM, so SIGKILL the process group.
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

type sessionDBusInhibitor struct {
	conn      *dbus.Conn
	dest      string
	path      dbus.ObjectPath
	uninhibit string
	cookie    uint32
	backend   string
	once      sync.Once
}

func (s *sessionDBusInhibitor) Backend() string { return s.backend }

func (s *sessionDBusInhibitor) Release() error {
	if s == nil {
		return nil
	}
	var err error
	s.once.Do(func() {
		if s.conn != nil {
			if s.cookie != 0 && s.uninhibit != "" {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				_ = s.conn.Object(s.dest, s.path).CallWithContext(ctx, s.uninhibit, 0, s.cookie).Err
				cancel()
			}
			err = s.conn.Close()
			s.conn = nil
		}
	})
	return err
}

type multiInhibitor struct {
	items []Inhibitor
	once  sync.Once
}

func (m *multiInhibitor) Backend() string {
	names := make([]string, 0, len(m.items))
	for _, it := range m.items {
		if it != nil {
			names = append(names, it.Backend())
		}
	}
	return strings.Join(names, "+")
}

func (m *multiInhibitor) Release() error {
	var errs []error
	m.once.Do(func() {
		for _, it := range m.items {
			if it != nil {
				if err := it.Release(); err != nil {
					errs = append(errs, err)
				}
			}
		}
	})
	return errors.Join(errs...)
}

func platformSupported() bool { return true }

func platformInhibit(ctx context.Context, reason string) (Inhibitor, error) {
	if reason == "" {
		reason = "Active TailConnect remote desktop session"
	}
	var items []Inhibitor
	if inh := inhibitViaLogind(ctx, reason); inh != nil {
		items = append(items, inh)
	} else if cliInh, err := inhibitViaSystemdCLI(reason); err == nil && cliInh != nil {
		items = append(items, cliInh)
	}
	// logind blocks system suspend, while GNOME Shell and desktop screensavers require a session-bus idle inhibitor to prevent screen blanking and auto-lock.
	if sessInh := inhibitViaSessionDBus(ctx, reason); sessInh != nil {
		items = append(items, sessInh)
	}
	switch len(items) {
	case 0:
		return nil, ErrUnsupported
	case 1:
		return items[0], nil
	default:
		return &multiInhibitor{items: items}, nil
	}
}

func inhibitViaSessionDBus(ctx context.Context, reason string) Inhibitor {
	conn, err := dbus.SessionBusPrivate()
	if err != nil {
		return nil
	}
	if conn.Auth(nil) != nil || conn.Hello() != nil {
		_ = conn.Close()
		return nil
	}
	// org.gnome.SessionManager Inhibit flags: 4 = suspend, 8 = idle (screen blank and auto-lock).
	var cookie uint32
	gnomeObj := conn.Object("org.gnome.SessionManager", dbus.ObjectPath("/org/gnome/SessionManager"))
	call := gnomeObj.CallWithContext(
		ctx,
		"org.gnome.SessionManager.Inhibit",
		0,
		"TailConnect",
		uint32(0),
		reason,
		uint32(4|8),
	)
	if call.Err == nil && call.Store(&cookie) == nil && cookie != 0 {
		return &sessionDBusInhibitor{
			conn:      conn,
			dest:      "org.gnome.SessionManager",
			path:      dbus.ObjectPath("/org/gnome/SessionManager"),
			uninhibit: "org.gnome.SessionManager.Uninhibit",
			cookie:    cookie,
			backend:   "gnome-session-inhibit",
		}
	}
	ssObj := conn.Object("org.freedesktop.ScreenSaver", dbus.ObjectPath("/org/freedesktop/ScreenSaver"))
	call = ssObj.CallWithContext(
		ctx,
		"org.freedesktop.ScreenSaver.Inhibit",
		0,
		"TailConnect",
		reason,
	)
	if call.Err == nil && call.Store(&cookie) == nil && cookie != 0 {
		return &sessionDBusInhibitor{
			conn:      conn,
			dest:      "org.freedesktop.ScreenSaver",
			path:      dbus.ObjectPath("/org/freedesktop/ScreenSaver"),
			uninhibit: "org.freedesktop.ScreenSaver.UnInhibit",
			cookie:    cookie,
			backend:   "freedesktop-screensaver-inhibit",
		}
	}
	_ = conn.Close()
	return nil
}

func inhibitViaLogind(ctx context.Context, reason string) Inhibitor {
	conn, err := dbus.SystemBusPrivate()
	if err != nil {
		return nil
	}
	var inhibitFile *os.File
	if conn.Auth(nil) == nil && conn.Hello() == nil {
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
		if call.Err == nil && call.Store(&fd) == nil {
			inhibitFile = os.NewFile(uintptr(fd), "logind-inhibit")
		}
	}
	// logind tracks the inhibit lock solely via the returned pipe FD, so the private D-Bus connection can close immediately.
	_ = conn.Close()
	if inhibitFile == nil {
		return nil
	}
	return &dbusInhibitor{file: inhibitFile, reason: reason}
}

func inhibitViaSystemdCLI(reason string) (Inhibitor, error) {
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
	woke := false
	if wakeDisplayViaMutterDBus(ctx) {
		woke = true
	}
	if wakeDisplayViaScreenSaverDBus(ctx) {
		woke = true
	}
	if woke {
		return nil
	}
	if wakeDisplayViaXsetDPMS(ctx) {
		return nil
	}
	return ErrUnsupported
}

func wakeDisplayViaMutterDBus(ctx context.Context) bool {
	conn, err := dbus.SessionBusPrivate()
	if err != nil {
		return false
	}
	defer func() { _ = conn.Close() }()
	if conn.Auth(nil) != nil || conn.Hello() != nil {
		return false
	}
	obj := conn.Object("org.gnome.Mutter.DisplayConfig", dbus.ObjectPath("/org/gnome/Mutter/DisplayConfig"))
	var current dbus.Variant
	if err := obj.CallWithContext(
		ctx,
		"org.freedesktop.DBus.Properties.Get",
		0,
		"org.gnome.Mutter.DisplayConfig",
		"PowerSaveMode",
	).Store(&current); err != nil {
		return false
	}
	mode, ok := current.Value().(int32)
	if !ok {
		return false
	}
	if mode == 0 {
		return true
	}
	return obj.CallWithContext(
		ctx,
		"org.freedesktop.DBus.Properties.Set",
		0,
		"org.gnome.Mutter.DisplayConfig",
		"PowerSaveMode",
		dbus.MakeVariant(int32(0)),
	).Err == nil
}

func wakeDisplayViaScreenSaverDBus(ctx context.Context) bool {
	conn, err := dbus.SessionBusPrivate()
	if err != nil {
		return false
	}
	defer func() { _ = conn.Close() }()
	if conn.Auth(nil) != nil || conn.Hello() != nil {
		return false
	}
	for _, target := range []struct{ name, path string }{
		{"org.freedesktop.ScreenSaver", "/org/freedesktop/ScreenSaver"},
		{"org.gnome.ScreenSaver", "/org/gnome/ScreenSaver"},
	} {
		obj := conn.Object(target.name, dbus.ObjectPath(target.path))
		if call := obj.CallWithContext(ctx, target.name+".SimulateUserActivity", 0); call.Err == nil {
			return true
		}
	}
	return false
}

func wakeDisplayViaXsetDPMS(ctx context.Context) bool {
	bin, err := exec.LookPath("xset")
	if err != nil {
		return false
	}
	wakeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return exec.CommandContext(wakeCtx, bin, "dpms", "force", "on").Run() == nil
}
