//go:build !darwin && !windows

package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"

	"github.com/itsarvinddev/tailconnect/internal/signaling"
)

func openViewerWindow(_ context.Context, url, _ string) error {
	if strings.TrimSpace(os.Getenv("DISPLAY")) == "" && strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) == "" {
		return signaling.ErrViewerWindowUnsupported
	}
	path, args := resolveViewerWindowCommandWithHost(url, detectLinuxDefaultDesktopFile(), defaultLinuxBrowserHost(exec.LookPath))
	if path == "" {
		return signaling.ErrViewerWindowUnsupported
	}
	cmd := exec.Command(path, args...)
	if attr := browserCmdSysProcAttr(); attr != nil {
		cmd.SysProcAttr = attr
	}
	if err := cmd.Start(); err != nil {
		return errors.New("could not start the viewer window browser")
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
