//go:build !windows

package signaling

import (
	"errors"
	"os/exec"
	"runtime"
)

func openURLInDefaultBrowser(targetURL string) error {
	bin, args := resolveDefaultBrowserCommand(runtime.GOOS, targetURL, exec.LookPath)
	if bin == "" {
		return errors.New("no default browser launcher (xdg-open / gio / open) found on this host")
	}
	cmd := exec.Command(bin, args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
