package applog

import (
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetupWritesStructuredAndStandardLogsToTheProfile(t *testing.T) {
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })

	dir := t.TempDir()
	logger, closeLog := Setup(dir, "host", slog.LevelInfo)
	logger.Info("peer connection", "state", "failed")
	log.Printf("[API] capture_start_failed")
	closeLog()

	raw, err := os.ReadFile(filepath.Join(Dir(dir), "host.log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"peer connection", "state=failed", "capture_start_failed"} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("log file lacks %q:\n%s", want, raw)
		}
	}
	info, err := os.Stat(filepath.Join(Dir(dir), "host.log"))
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode&0o077 != 0 && os.PathSeparator == '/' {
		t.Fatalf("log file is readable by other users: %v", mode)
	}
}

func TestSetupWithoutAProfileStillLogs(t *testing.T) {
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })

	logger, closeLog := Setup("", "host", slog.LevelInfo)
	defer closeLog()
	logger.Info("no profile folder")
}

func TestRotationKeepsOnePreviousFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "host.log")
	file, err := openRotating(path, 64)
	if err != nil {
		t.Fatal(err)
	}
	line := []byte(strings.Repeat("x", 40) + "\n")
	for range 5 {
		if _, err := file.Write(line); err != nil {
			t.Fatal(err)
		}
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(line); err == nil {
		t.Fatal("write after close succeeded")
	}

	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("kept %d files, want the current one and one previous", len(entries))
	}
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() > 64 {
			t.Fatalf("%s grew to %d bytes past the limit", entry.Name(), info.Size())
		}
	}
}
