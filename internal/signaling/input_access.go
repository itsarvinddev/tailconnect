package signaling

import (
	"context"
	"errors"
	"log"
	"os"
	"os/exec"
	"time"
)

const inputAccessScript = `set -e
modprobe uinput 2>/dev/null || true
mkdir -p /etc/udev/rules.d
printf '%s\n' 'KERNEL=="uinput", SUBSYSTEM=="misc", TAG+="uaccess", OPTIONS+="static_node=uinput"' > /etc/udev/rules.d/70-tailconnect-uinput.rules
rm -f /etc/udev/rules.d/70-tailassist-uinput.rules
udevadm control --reload-rules
udevadm trigger --name-match=uinput
udevadm settle --timeout=5`

var (
	errInputAccessCancelled   = errors.New("the password prompt was closed")
	errInputAccessUnavailable = errors.New("no system password prompt is available")
)

type inputAccessRunner struct {
	lookPath func(string) (string, error)
	run      func(ctx context.Context, name string, args ...string) error
}

var systemInputAccess = inputAccessRunner{
	lookPath: exec.LookPath,
	run: func(ctx context.Context, name string, args ...string) error {
		out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
		if err != nil {
			log.Printf("[Setup] allowing input control: %v: %s", err, out)
		}
		return err
	},
}

func (r inputAccessRunner) grant(ctx context.Context) error {
	pkexec, err := r.lookPath("pkexec")
	if err != nil {
		return errInputAccessUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	err = r.run(ctx, pkexec, "/bin/sh", "-c", inputAccessScript)
	var exit interface{ ExitCode() int }
	if errors.As(err, &exit) {
		switch exit.ExitCode() {
		case 126:
			return errInputAccessCancelled
		case 127:
			return errInputAccessUnavailable
		}
	}
	return err
}

func uinputWritable() bool {
	f, err := os.OpenFile("/dev/uinput", os.O_WRONLY, 0)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}
