//go:build linux

package clipboard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLinuxWatchWaylandDoesNotPollWithoutDataControl(t *testing.T) {
	tmp := t.TempDir()
	logFile := filepath.Join(tmp, "calls.log")
	fakeWlPaste := filepath.Join(tmp, "wl-paste")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"" + logFile + "\"\n" +
		"if [ \"$1\" = \"--watch\" ]; then\n" +
		"  echo \"Watch mode requires a compositor that supports the wlroots data-control protocol\" >&2\n" +
		"  exit 1\n" +
		"fi\n" +
		"exit 0\n"
	if err := os.WriteFile(fakeWlPaste, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake wl-paste: %v", err)
	}

	syncer := &SystemSyncer{
		PollInterval: 20 * time.Millisecond,
		getenv: func(k string) string {
			if k == "WAYLAND_DISPLAY" {
				return "wayland-0"
			}
			return ""
		},
		lookPath: func(name string) (string, error) {
			if name == "wl-paste" {
				return fakeWlPaste, nil
			}
			return "", errors.New("not found")
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	ch, err := syncer.Watch(ctx)
	if err != nil {
		t.Fatalf("Watch returned unexpected error: %v", err)
	}

	// Channel must close promptly without falling back to polling wl-paste.
	select {
	case _, open := <-ch:
		if open {
			t.Fatal("expected closed channel when compositor lacks data-control")
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for Wayland watcher to exit cleanly")
	}

	// Wait longer than multiple PollIntervals and verify only the single --watch
	// probe ran (zero polling invocations that would flash GNOME Dock windows).
	time.Sleep(100 * time.Millisecond)
	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read calls.log: %v", err)
	}
	lines := 0
	for _, b := range raw {
		if b == '\n' {
			lines++
		}
	}
	if lines != 1 {
		t.Fatalf("expected exactly 1 --watch call and zero polling calls, got %d:\n%s", lines, string(raw))
	}
}

func TestLinuxWatchWaylandEventDrivenUpdates(t *testing.T) {
	tmp := t.TempDir()
	fakeWlPaste := filepath.Join(tmp, "wl-paste")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"--watch\" ]; then\n" +
		"  echo changed\n" +
		"  sleep 0.05\n" +
		"  exit 0\n" +
		"fi\n" +
		"if [ \"$1\" = \"--list-types\" ]; then\n" +
		"  echo text/plain\n" +
		"  exit 0\n" +
		"fi\n" +
		"printf 'hello-wayland'\n"
	if err := os.WriteFile(fakeWlPaste, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake wl-paste: %v", err)
	}

	syncer := &SystemSyncer{
		getenv: func(k string) string {
			if k == "WAYLAND_DISPLAY" {
				return "wayland-0"
			}
			return ""
		},
		lookPath: func(name string) (string, error) {
			if name == "wl-paste" {
				return fakeWlPaste, nil
			}
			return "", errors.New("not found")
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	ch, err := syncer.Watch(ctx)
	if err != nil {
		t.Fatalf("Watch failed: %v", err)
	}

	select {
	case item, ok := <-ch:
		if !ok {
			t.Fatal("channel closed before delivering clipboard item")
		}
		if string(item.Data) != "hello-wayland" {
			t.Fatalf("expected hello-wayland, got %q", string(item.Data))
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for event-driven clipboard update")
	}
}

func TestLinuxCanPollInBackgroundDisabledOnWayland(t *testing.T) {
	waylandSyncer := &SystemSyncer{
		getenv: func(k string) string {
			if k == "WAYLAND_DISPLAY" {
				return "wayland-0"
			}
			return ""
		},
	}
	if waylandSyncer.CanPollInBackground() {
		t.Fatal("expected CanPollInBackground=false on Wayland to prevent GNOME dock expansion")
	}

	x11Syncer := &SystemSyncer{
		getenv: func(k string) string {
			if k == "DISPLAY" {
				return ":0"
			}
			return ""
		},
	}
	if !x11Syncer.CanPollInBackground() {
		t.Fatal("expected CanPollInBackground=true on X11")
	}
}
