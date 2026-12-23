//go:build linux

package clipboard

import (
	"bytes"
	"context"
	"errors"
	"net"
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

	select {
	case _, open := <-ch:
		if open {
			t.Fatal("expected closed channel when compositor lacks data-control")
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for Wayland watcher to exit cleanly")
	}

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
		waylandSocket: func() bool { return false },
	}
	if !x11Syncer.CanPollInBackground() {
		t.Fatal("expected CanPollInBackground=true on X11")
	}
}

func TestLinuxWaylandIsRecognisedWithoutSessionVariables(t *testing.T) {
	stripped := &SystemSyncer{
		getenv:        func(string) string { return "" },
		waylandSocket: func() bool { return true },
	}
	if stripped.CanPollInBackground() {
		t.Fatal("polling allowed on a Wayland desktop started without session variables")
	}

	declaredX11 := &SystemSyncer{
		getenv: func(k string) string {
			if k == "XDG_SESSION_TYPE" {
				return "x11"
			}
			return ""
		},
		waylandSocket: func() bool { return true },
	}
	if !declaredX11.CanPollInBackground() {
		t.Fatal("an explicit X11 session must keep polling")
	}
}

func TestHasWaylandSocketReadsTheRuntimeDirectory(t *testing.T) {
	dir := t.TempDir()
	if hasWaylandSocket(dir) {
		t.Fatal("empty directory reported a compositor socket")
	}
	if err := os.WriteFile(filepath.Join(dir, "wayland-0"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if hasWaylandSocket(dir) {
		t.Fatal("a regular file was taken for a compositor socket")
	}
	listener, err := net.Listen("unix", filepath.Join(dir, "wayland-1"))
	if err != nil {
		t.Skipf("cannot create a unix socket here: %v", err)
	}
	defer listener.Close()
	if !hasWaylandSocket(dir) {
		t.Fatal("compositor socket not found")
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

func TestLinuxClipboardXselFallbackAndWlCopyPlainText(t *testing.T) {
	tmp := t.TempDir()
	xselLog := filepath.Join(tmp, "xsel.log")
	xselBin := filepath.Join(tmp, "xsel")
	xselScript := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + xselLog + "'\nif [ \"$2\" = \"--output\" ]; then printf 'from-xsel'; else cat >/dev/null; fi\n"
	if err := os.WriteFile(xselBin, []byte(xselScript), 0o755); err != nil {
		t.Fatal(err)
	}

	syncer := &SystemSyncer{
		getenv: func(k string) string {
			if k == "DISPLAY" {
				return ":0"
			}
			return ""
		},
		waylandSocket: func() bool { return false },
		lookPath: func(name string) (string, error) {
			if name == "xsel" {
				return xselBin, nil
			}
			return "", errors.New("not found")
		},
	}

	item, err := syncer.Read(context.Background())
	if err != nil || item.MIMEType != "text/plain" || string(item.Data) != "from-xsel" {
		t.Fatalf("xsel Read = (%+v, %v)", item, err)
	}
	if err := syncer.Write(context.Background(), Item{MIMEType: "text/plain", Data: []byte("to-xsel")}); err != nil {
		t.Fatalf("xsel Write: %v", err)
	}
	logBytes, err := os.ReadFile(xselLog)
	if err != nil || !strings.Contains(string(logBytes), "--clipboard --output") || !strings.Contains(string(logBytes), "--clipboard --input") {
		t.Fatalf("unexpected xsel invocations: %s (%v)", string(logBytes), err)
	}
}
