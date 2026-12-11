//go:build linux

package power

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestDBusInhibitorZeroValueReleaseIsNoopAndPreservesStdin(t *testing.T) {
	// Zero-value &dbusInhibitor{}.Release() must be a safe no-op and must never
	// close FD 0 (stdin).
	var zero dbusInhibitor
	if err := zero.Release(); err != nil {
		t.Fatalf("zero-value Release() returned error: %v", err)
	}
	if err := zero.Release(); err != nil {
		t.Fatalf("repeated zero-value Release() returned error: %v", err)
	}
	var nilInh *dbusInhibitor
	if err := nilInh.Release(); err != nil {
		t.Fatalf("nil Release() returned error: %v", err)
	}

	// Verify FD 0 is still open (if it was open in this test runner).
	if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, 0, syscall.F_GETFD, 0); errno == syscall.EBADF {
		t.Fatal("FD 0 (stdin) became invalid after zero-value dbusInhibitor.Release()")
	}

	// Verify a real pipe FD wrapped in dbusInhibitor closes cleanly on Release().
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	inh := &dbusInhibitor{file: w, reason: "test"}
	if err := inh.Release(); err != nil {
		t.Fatalf("Release() failed: %v", err)
	}
	if err := inh.Release(); err != nil {
		t.Fatalf("second Release() failed: %v", err)
	}
	buf := make([]byte, 1)
	if n, rErr := r.Read(buf); n != 0 || !errors.Is(rErr, io.EOF) {
		t.Fatalf("expected EOF on inhibit pipe after Release(), got n=%d err=%v", n, rErr)
	}
}

func TestSystemdInhibitorKillsEntireProcessGroup(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not found")
	}
	// Launch a shell in its own process group that spawns a background sleep
	// child and prints the child's PID so we can assert no orphan survives.
	cmd := exec.Command(sh, "-c", "sleep 60 & echo $!; wait")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	rawPID := make([]byte, 32)
	n, err := stdout.Read(rawPID)
	if err != nil || n == 0 {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
		t.Fatalf("failed reading child PID: n=%d err=%v", n, err)
	}
	childPID, err := strconv.Atoi(strings.TrimSpace(string(rawPID[:n])))
	if err != nil || childPID <= 0 {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
		t.Fatalf("invalid child PID %q: %v", string(rawPID[:n]), err)
	}

	inh := &systemdInhibitor{cmd: cmd}
	if err := inh.Release(); err != nil {
		t.Fatalf("Release() failed: %v", err)
	}

	// Verify neither the process group nor the child sleep survived as an orphan.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(childPID, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(childPID, syscall.SIGKILL)
	t.Fatalf("child process %d survived systemdInhibitor.Release() as an orphan", childPID)
}
