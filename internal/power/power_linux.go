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

func platformSupported() bool { return true }

func platformInhibit(ctx context.Context, reason string) (Inhibitor, error) {
	if reason == "" {
		reason = "Active TailConnect remote desktop session"
	}
	if inh := inhibitViaLogind(ctx, reason); inh != nil {
		return inh, nil
	}
	return inhibitViaSystemdCLI(reason)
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
	if wakeDisplayViaScreenSaverDBus(ctx) {
		return nil
	}
	if wakeDisplayViaXsetDPMS(ctx) {
		return nil
	}
	return ErrUnsupported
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
