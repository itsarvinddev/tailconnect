//go:build darwin

package power

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"time"
)

// caffeinateInhibitor keeps `caffeinate` alive; terminating it releases the
// assertion. Using the CLI avoids cgo and the IOKit framework dependency.
type caffeinateInhibitor struct {
	cmd  *exec.Cmd
	once sync.Once
}

func (c *caffeinateInhibitor) Backend() string { return "caffeinate" }

func (c *caffeinateInhibitor) Release() error {
	var err error
	c.once.Do(func() {
		if c.cmd == nil || c.cmd.Process == nil {
			return
		}
		if killErr := c.cmd.Process.Kill(); killErr != nil {
			err = killErr
		}
		_ = c.cmd.Wait()
	})
	return err
}

func platformSupported() bool { return true }

func platformInhibit(_ context.Context, _ string) (Inhibitor, error) {
	// -d prevents display sleep, -i prevents idle system sleep, -s prevents
	// system sleep while on AC power.
	// Tie the assertion to the engine even if it exits before Release.
	cmd := exec.Command("/usr/bin/caffeinate", "-d", "-i", "-s", "-w", strconv.Itoa(os.Getpid()))
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &caffeinateInhibitor{cmd: cmd}, nil
}

func platformWakeDisplay(ctx context.Context) error {
	// -u declares user activity, which wakes the display and resets the idle timer.
	wakeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return exec.CommandContext(wakeCtx, "/usr/bin/caffeinate", "-u", "-t", "1").Run()
}
