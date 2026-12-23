//go:build linux

package clipboard

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/sessionenv"
)

type SystemSyncer struct {
	PollInterval  time.Duration
	getenv        func(string) string
	lookPath      func(string) (string, error)
	waylandSocket func() bool
}

func NewPlatformSyncer() Syncer {
	return &SystemSyncer{PollInterval: 750 * time.Millisecond}
}

func (s *SystemSyncer) getEnv(key string) string {
	if s.getenv != nil {
		return s.getenv(key)
	}
	return os.Getenv(key)
}

func (s *SystemSyncer) findBin(name string) (string, error) {
	if s.lookPath != nil {
		return s.lookPath(name)
	}
	return exec.LookPath(name)
}

// wl-paste falls back to the default
// Wayland socket in XDG_RUNTIME_DIR even when WAYLAND_DISPLAY is unset, so
// Wayland detection must probe runtime sockets too.
func (s *SystemSyncer) isWayland() bool {
	if strings.TrimSpace(s.getEnv("WAYLAND_DISPLAY")) != "" {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(s.getEnv("XDG_SESSION_TYPE"))) {
	case "wayland":
		return true
	case "x11":
		return false
	}
	if s.waylandSocket != nil {
		return s.waylandSocket()
	}
	return hasWaylandSocket(strings.TrimSpace(s.getEnv("XDG_RUNTIME_DIR")))
}

func hasWaylandSocket(runtimeDir string) bool {
	if runtimeDir == "" {
		runtimeDir = "/run/user/" + strconv.Itoa(os.Getuid())
	}
	entries, err := os.ReadDir(runtimeDir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.Type()&os.ModeSocket != 0 && sessionenv.IsWaylandSocketName(entry.Name()) {
			return true
		}
	}
	return false
}

// Invoking wl-paste or wl-copy
// spawns a transient XDG toplevel window to acquire clipboard focus, causing
// dock flicker and lag if polled periodically.
func (s *SystemSyncer) CanPollInBackground() bool {
	return !s.isWayland()
}

func (s *SystemSyncer) Read(ctx context.Context) (Item, error) {
	if s.isWayland() {
		if wlPaste, err := s.findBin("wl-paste"); err == nil {
			return readWaylandClipboard(ctx, wlPaste)
		}
	}

	if xclip, err := s.findBin("xclip"); err == nil {
		return readX11Clipboard(ctx, xclip)
	}

	if xsel, err := s.findBin("xsel"); err == nil {
		return readXselClipboard(ctx, xsel)
	}

	if wlPaste, err := s.findBin("wl-paste"); err == nil {
		return readWaylandClipboard(ctx, wlPaste)
	}

	return Item{}, errors.New("no Linux clipboard utility (wl-paste/xclip/xsel) found")
}

func readWaylandClipboard(ctx context.Context, wlPaste string) (Item, error) {
	typesOut, tErr := limitedOutput(ctx, wlPaste, "--list-types")
	if tErr != nil {
		return Item{}, tErr
	}
	if sensitiveTypes(string(typesOut)) {
		return Item{MIMEType: "text/plain", Sensitive: true}, nil
	}
	if files, ok := fileMIME(string(typesOut)); ok {
		data, err := limitedOutput(ctx, wlPaste, "--no-newline", "--type", files)
		if err != nil {
			return Item{}, err
		}
		return nativeFileReferenceItem(data, files)
	}
	selected, ok := preferredMIME(string(typesOut))
	if !ok {
		return Item{}, ErrUnsupportedMIME
	}
	out, err := limitedOutput(ctx, wlPaste, "--no-newline", "--type", selected)
	if err != nil {
		return Item{}, err
	}
	m, err := NormalizeMIME(selected)
	if err != nil {
		m = "text/plain"
	}
	item := Item{MIMEType: m, Data: out}
	return item, ValidateItem(item)
}

func readX11Clipboard(ctx context.Context, xclip string) (Item, error) {
	typesOut, err := limitedOutput(ctx, xclip, "-o", "-selection", "clipboard", "-target", "TARGETS")
	if err != nil {
		return Item{}, err
	}
	if sensitiveTypes(string(typesOut)) {
		return Item{MIMEType: "text/plain", Sensitive: true}, nil
	}
	if files, ok := fileMIME(string(typesOut)); ok {
		data, err := limitedOutput(ctx, xclip, "-o", "-selection", "clipboard", "-target", files)
		if err != nil {
			return Item{}, err
		}
		return nativeFileReferenceItem(data, files)
	}
	selected, ok := preferredMIME(string(typesOut))
	if !ok {
		return Item{}, ErrUnsupportedMIME
	}
	out, err := limitedOutput(ctx, xclip, "-o", "-selection", "clipboard", "-target", selected)
	if err != nil {
		return Item{}, err
	}
	m, err := NormalizeMIME(selected)
	if err != nil {
		m = "text/plain"
	}
	item := Item{MIMEType: m, Data: out}
	return item, ValidateItem(item)
}

func readXselClipboard(ctx context.Context, xsel string) (Item, error) {
	out, err := limitedOutput(ctx, xsel, "--clipboard", "--output")
	if err != nil {
		return Item{}, err
	}
	item := Item{MIMEType: "text/plain", Data: out}
	return item, ValidateItem(item)
}

func (s *SystemSyncer) Write(ctx context.Context, item Item) error {
	if err := ValidateItem(item); err != nil {
		return err
	}
	m, _ := NormalizeMIME(item.MIMEType)
	if s.isWayland() {
		if wlCopy, err := s.findBin("wl-copy"); err == nil {
			cmd := exec.CommandContext(ctx, wlCopy, wlCopyArgsForMIME(m)...)
			cmd.Stdin = bytes.NewReader(item.Data)
			return cmd.Run()
		}
	}
	if xclip, err := s.findBin("xclip"); err == nil {
		args := []string{"-i", "-selection", "clipboard"}
		if m != "text/plain" {
			// Omitting -target for plain text makes
			// xclip advertise UTF8_STRING/STRING/TEXT for terminals, GTK, and
			// Qt apps; explicit -target is only used for non-plain MIME types.
			args = append(args, "-target", m)
		}
		cmd := exec.CommandContext(ctx, xclip, args...)
		cmd.Stdin = bytes.NewReader(item.Data)
		return cmd.Run()
	}
	if m == "text/plain" {
		if xsel, err := s.findBin("xsel"); err == nil {
			cmd := exec.CommandContext(ctx, xsel, "--clipboard", "--input")
			cmd.Stdin = bytes.NewReader(item.Data)
			return cmd.Run()
		}
	}
	if wlCopy, err := s.findBin("wl-copy"); err == nil {
		cmd := exec.CommandContext(ctx, wlCopy, wlCopyArgsForMIME(m)...)
		cmd.Stdin = bytes.NewReader(item.Data)
		return cmd.Run()
	}
	return errors.New("no Linux clipboard utility (wl-copy/xclip/xsel) found")
}

func (s *SystemSyncer) WriteFiles(ctx context.Context, paths []string) error {
	if err := validateFilePaths(paths); err != nil {
		return err
	}
	data := fileURIs(paths)
	if s.isWayland() {
		if bin, err := s.findBin("wl-copy"); err == nil {
			cmd := exec.CommandContext(ctx, bin, "--type", "text/uri-list")
			cmd.Stdin = bytes.NewReader(data)
			return cmd.Run()
		}
	}
	if bin, err := s.findBin("xclip"); err == nil {
		cmd := exec.CommandContext(ctx, bin, "-i", "-selection", "clipboard", "-target", "text/uri-list")
		cmd.Stdin = bytes.NewReader(data)
		return cmd.Run()
	}
	return errors.New("no Linux clipboard utility supports file references")
}

func (s *SystemSyncer) ReadFiles(ctx context.Context) ([]string, error) {
	item, err := s.Read(ctx)
	if err != nil {
		return nil, err
	}
	if item.MIMEType != FileReferenceMIME {
		return nil, nil
	}
	return DecodeFileReferences(item)
}

func (s *SystemSyncer) Watch(ctx context.Context) (<-chan Item, error) {
	if s.isWayland() {
		return s.watchWayland(ctx)
	}
	if strings.TrimSpace(s.getEnv("DISPLAY")) == "" {
		return nil, errors.New("no X11 DISPLAY set for clipboard watching")
	}
	if _, err := s.findBin("xclip"); err != nil {
		if _, xselErr := s.findBin("xsel"); xselErr != nil {
			return nil, errors.New("xclip or xsel not found for X11 clipboard watching")
		}
	}

	interval := s.PollInterval
	if interval <= 0 {
		interval = 750 * time.Millisecond
	}
	ch := make(chan Item, 4)
	go func() {
		defer close(ch)
		var lastHash string
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				item, err := s.Read(ctx)
				if err != nil {
					continue
				}
				h := Fingerprint(item)
				if item.Sensitive {
					h = "sensitive"
				}
				if h != lastHash {
					lastHash = h
					select {
					case ch <- item:
					default:
					}
				}
			}
		}
	}()
	return ch, nil
}

// wl-paste --watch uses the data-control
// protocol without creating surfaces and exits cleanly on compositors without
// it (such as GNOME/Mutter), so Watch must not fall back to polling.
func (s *SystemSyncer) watchWayland(ctx context.Context) (<-chan Item, error) {
	wlPaste, err := s.findBin("wl-paste")
	if err != nil {
		return nil, errors.New("wl-paste not found for Wayland clipboard watching")
	}
	echoBin, err := s.findBin("echo")
	if err != nil {
		echoBin = "echo"
	}

	cmd := exec.CommandContext(ctx, wlPaste, "--watch", echoBin, "changed")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, err
	}

	ch := make(chan Item, 4)
	go func() {
		defer close(ch)
		defer func() { _ = cmd.Wait() }()

		var lastHash string
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if ctx.Err() != nil {
				return
			}
			readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			item, readErr := readWaylandClipboard(readCtx, wlPaste)
			cancel()
			if readErr != nil {
				continue
			}
			h := Fingerprint(item)
			if item.Sensitive || h != lastHash {
				lastHash = h
				select {
				case ch <- item:
				default:
				}
			}
		}
	}()
	return ch, nil
}
