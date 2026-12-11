//go:build linux

package clipboard

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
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

func TestLinuxTypedClipboardPNGAndCopiedFiles(t *testing.T) {
	tmp := t.TempDir()
	dataPath := filepath.Join(tmp, "data")
	typesPath := filepath.Join(tmp, "types")
	logPath := filepath.Join(tmp, "calls")
	bin := filepath.Join(tmp, "wl-paste")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + logPath + "'\nif [ \"$1\" = \"--list-types\" ]; then cat '" + typesPath + "'; else cat '" + dataPath + "'; fi\n"
	if err := os.WriteFile(bin, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	png := testPNG(t)
	if err := os.WriteFile(dataPath, png, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(typesPath, []byte("text/plain\nimage/png\n"), 0600); err != nil {
		t.Fatal(err)
	}
	item, err := readWaylandClipboard(context.Background(), bin)
	if err != nil || item.MIMEType != "image/png" || !bytes.Equal(item.Data, png) {
		t.Fatalf("typed PNG read: %s %v", item.MIMEType, err)
	}
	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), "--no-newline --type image/png") {
		t.Fatalf("PNG MIME was not requested explicitly: %s", log)
	}
	file := filepath.Join(tmp, "copied #日本語.txt")
	if err := os.WriteFile(file, []byte("copied"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dataPath, fileURIs([]string{file}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(typesPath, []byte("text/plain\ntext/uri-list\n"), 0600); err != nil {
		t.Fatal(err)
	}
	item, err = readWaylandClipboard(context.Background(), bin)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := DecodeFileReferences(item)
	if err != nil || len(paths) != 1 || paths[0] != file {
		t.Fatalf("explicit file clipboard: %v %v", paths, err)
	}
	if err := os.WriteFile(typesPath, []byte("text/uri-list\nx-kde-passwordManagerHint\n"), 0600); err != nil {
		t.Fatal(err)
	}
	item, err = readWaylandClipboard(context.Background(), bin)
	if err != nil || !item.Sensitive || len(item.Data) != 0 {
		t.Fatalf("secret-marked file list escaped: %v", err)
	}
}
