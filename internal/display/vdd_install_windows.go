//go:build windows

package display

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

func InstallVirtualDriver(ctx context.Context) error {
	exe, e := os.Executable()
	if e != nil {
		return e
	}
	script := filepath.Join(filepath.Dir(exe), "Install-VirtualDisplay.ps1")
	if _, e = os.Stat(script); e != nil {
		return fmt.Errorf("driver installer is missing from this package: %w", e)
	}
	dir, e := os.MkdirTemp("", "tailconnect-vdd-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(dir)
	driverURL, hash := VDDAMD64URL, VDDAMD64SHA256
	nativeArch := os.Getenv("PROCESSOR_ARCHITEW6432")
	if nativeArch == "" {
		nativeArch = os.Getenv("PROCESSOR_ARCHITECTURE")
	}
	if runtime.GOARCH == "arm64" || strings.EqualFold(nativeArch, "ARM64") {
		driverURL, hash = VDDARM64URL, VDDARM64SHA256
	} else if runtime.GOARCH != "amd64" {
		return ErrUnsupported
	}
	for _, a := range []struct{ url, hash, name string }{{driverURL, hash, "driver.zip"}, {VDDHelperURL, VDDHelperSHA256, "helper.zip"}} {
		if e = downloadApprovedArchive(ctx, a.url, a.hash, filepath.Join(dir, a.name)); e != nil {
			return e
		}
	}
	args := []string{"-NoProfile", "-ExecutionPolicy", "Bypass", "-File", script, "-DriverArchive", filepath.Join(dir, "driver.zip"), "-HelperArchive", filepath.Join(dir, "helper.zip")}
	sysDir, sysErr := windows.GetSystemDirectory()
	if sysErr != nil || sysDir == "" {
		root := os.Getenv("SystemRoot")
		if root == "" {
			root = `C:\Windows`
		}
		sysDir = filepath.Join(root, "System32")
	}
	cmd := exec.CommandContext(ctx, filepath.Join(sysDir, "WindowsPowerShell", "v1.0", "powershell.exe"), args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, e := cmd.CombinedOutput()
	if e != nil {
		return fmt.Errorf("virtual display setup: %w: %s", e, strings.TrimSpace(string(out)))
	}
	return nil
}
func downloadApprovedArchive(ctx context.Context, source, hash, destination string) error {
	client := &http.Client{Timeout: 90 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 8 {
			return fmt.Errorf("too many redirects")
		}
		if req.URL.Scheme != "https" {
			return fmt.Errorf("driver download requires HTTPS")
		}
		return nil
	}}
	u, e := url.Parse(source)
	if e != nil || u.Scheme != "https" || u.Host != "github.com" {
		return fmt.Errorf("invalid pinned driver URL")
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if e != nil {
		return e
	}
	resp, e := client.Do(req)
	if e != nil {
		return e
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("driver download HTTP %d", resp.StatusCode)
	}
	data, e := io.ReadAll(io.LimitReader(resp.Body, maxDriverArchive+1))
	if e != nil {
		return e
	}
	if len(data) > maxDriverArchive {
		return fmt.Errorf("driver archive too large")
	}
	if e = validateDriverArchive(data, hash); e != nil {
		return e
	}
	return os.WriteFile(destination, data, 0600)
}
