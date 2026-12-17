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

const (
	caffeinateBin                = "/usr/bin/caffeinate"
	caffeinatePreventDisplayIdle = "-d"
	caffeinatePreventSystemIdle  = "-i"
	caffeinatePreventACSleep     = "-s"
	caffeinateWatchPID           = "-w"
	caffeinateDeclareUserActive  = "-u"
	caffeinateTimeoutFlag        = "-t"
)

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
	cmd := exec.Command(
		caffeinateBin,
		caffeinatePreventDisplayIdle,
		caffeinatePreventSystemIdle,
		caffeinatePreventACSleep,
		caffeinateWatchPID, strconv.Itoa(os.Getpid()),
	)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &caffeinateInhibitor{cmd: cmd}, nil
}

func platformWakeDisplay(ctx context.Context) error {
	wakeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return exec.CommandContext(wakeCtx, caffeinateBin, caffeinateDeclareUserActive, caffeinateTimeoutFlag, "1").Run()
}
