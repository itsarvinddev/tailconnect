//go:build !windows

package updater

import (
	"os"
	"os/exec"
	"syscall"
)

func configureDetached(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
func configureHidden(cmd *exec.Cmd)   {}
func environ() []string               { return os.Environ() }
func terminateLaunched(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Process.Kill()
	}
}

func startSuccessor(cmd *exec.Cmd) (func(), func(), error) {
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	return func() { terminateLaunched(cmd) }, func() {}, nil
}
