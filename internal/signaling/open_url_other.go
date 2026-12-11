//go:build !windows

package signaling

import (
	"errors"
	"os/exec"
	"runtime"
)

// openURLInDefaultBrowser opens targetURL via the OS default URL handler
// (`open` on macOS, `xdg-open` / `gio open` on Linux) so Tailscale SSO login
// always lands in the user's real default browser profile.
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
