//go:build darwin

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/signaling"
)

// openViewerWindow asks the native TailAssist app, over its private overlay
// bridge socket, to open a second window for a loopback dashboard URL.
func openViewerWindow(ctx context.Context, url, title string) error {
	path, nonce := os.Getenv("TAILASSIST_DARWIN_OVERLAY_SOCK"), os.Getenv("TAILASSIST_NATIVE_UPDATE_NONCE")
	if !filepath.IsAbs(path) || len(nonce) < 32 || len(nonce) > 128 {
		return signaling.ErrViewerWindowUnsupported
	}
	info, err := os.Lstat(path)
	if err != nil {
		return signaling.ErrViewerWindowUnsupported
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || owner.Uid != uint32(os.Getuid()) || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm()&0o077 != 0 {
		return signaling.ErrViewerWindowUnsupported
	}
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(bounded, "unix", path)
	if err != nil {
		return errors.New("native viewer window bridge unavailable")
	}
	defer conn.Close()
	deadline, _ := bounded.Deadline()
	if err = conn.SetDeadline(deadline); err != nil {
		return err
	}
	stop := context.AfterFunc(bounded, func() { _ = conn.Close() })
	defer stop()
	if err = json.NewEncoder(conn).Encode(struct {
		Kind  string `json:"kind"`
		Nonce string `json:"nonce"`
		URL   string `json:"viewer_url"`
		Title string `json:"viewer_title"`
	}{"open_viewer_window", nonce, url, title}); err != nil {
		return errors.New("native viewer window request failed")
	}
	line, err := bufio.NewReaderSize(conn, 4096).ReadSlice('\n')
	if err != nil {
		return errors.New("native viewer window reply missing")
	}
	var result struct {
		OK    bool   `json:"ok"`
		Error string `json:"error,omitempty"`
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&result); err != nil {
		return errors.New("invalid native viewer window reply")
	}
	if err = decoder.Decode(new(any)); err != io.EOF {
		return errors.New("trailing native viewer window reply")
	}
	if !result.OK {
		return errors.New("native application did not open the viewer window")
	}
	return nil
}
