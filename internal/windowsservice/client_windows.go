//go:build windows

package windowsservice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/tailscale/go-winio"
	"golang.org/x/sys/windows"
)

type config struct {
	OwnerSID    string            `json:"owner_sid"`
	ServicePath string            `json:"service_path"`
	ServiceHash string            `json:"service_hash"`
	Clients     map[string]string `json:"clients"`
}

// configPath is empty, so nothing opens, when ProgramData is unset or relative.
func configPath() string {
	root := os.Getenv("ProgramData")
	if !filepath.IsAbs(root) {
		return ""
	}
	return filepath.Join(root, "TailAssist", "RemoteUnlock", "config.json")
}
func readConfig() (config, error) {
	var c config
	path := configPath()
	if path == "" {
		return c, errors.New("ProgramData folder unknown")
	}
	f, e := os.Open(path)
	if e != nil {
		return c, e
	}
	b, e := readBounded(f, MaxMessage)
	f.Close()
	if e != nil {
		return c, errors.New("invalid broker configuration")
	}
	e = json.Unmarshal(b, &c)
	if e != nil {
		return c, e
	}
	if _, e = windows.StringToSid(c.OwnerSID); e != nil {
		return c, e
	}
	if !filepath.IsAbs(c.ServicePath) || len(c.ServiceHash) != 64 || len(c.Clients) == 0 {
		return c, errors.New("invalid broker configuration")
	}
	return c, nil
}

type cachedHash struct {
	size   int64
	mod    time.Time
	hash   string
	fileID uint64
	volume uint32
}

var protectedHashes sync.Map

// Administrator-protected images cannot be changed by the owner. Cache their
// digest by size/mtime; rehash on installation changes rather than per frame.
func fileHash(path string) (string, error) {
	f, e := os.Open(path)
	if e != nil {
		return "", e
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil {
		return "", e
	}
	var fileInfo windows.ByHandleFileInformation
	if e = windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &fileInfo); e != nil {
		return "", e
	}
	fileID := uint64(fileInfo.FileIndexHigh)<<32 | uint64(fileInfo.FileIndexLow)
	key := strings.ToLower(filepath.Clean(path))
	if cached, ok := protectedHashes.Load(key); ok {
		v := cached.(cachedHash)
		if v.size == info.Size() && v.mod.Equal(info.ModTime()) && v.fileID == fileID && v.volume == fileInfo.VolumeSerialNumber {
			return v.hash, nil
		}
	}
	h := sha256.New()
	if _, e = io.Copy(h, f); e != nil {
		return "", e
	}
	sum := hex.EncodeToString(h.Sum(nil))
	protectedHashes.Store(key, cachedHash{size: info.Size(), mod: info.ModTime(), hash: sum, fileID: fileID, volume: fileInfo.VolumeSerialNumber})
	return sum, nil
}

func imagePath(pid uint32) (string, windows.Token, uint64, error) {
	h, e := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if e != nil {
		return "", 0, 0, e
	}
	defer windows.CloseHandle(h)
	b := make([]uint16, 32768)
	n := uint32(len(b))
	if e = windows.QueryFullProcessImageName(h, 0, &b[0], &n); e != nil {
		return "", 0, 0, e
	}
	var t windows.Token
	if e = windows.OpenProcessToken(h, windows.TOKEN_QUERY, &t); e != nil {
		return "", 0, 0, e
	}
	var birth, exit, kernel, user windows.Filetime
	if e = windows.GetProcessTimes(h, &birth, &exit, &kernel, &user); e != nil {
		t.Close()
		return "", 0, 0, e
	}
	return windows.UTF16ToString(b[:n]), t, uint64(birth.HighDateTime)<<32 | uint64(birth.LowDateTime), nil
}
func sessionOf(t windows.Token) (uint32, error) {
	var s, n uint32
	e := windows.GetTokenInformation(t, windows.TokenSessionId, (*byte)(unsafe.Pointer(&s)), 4, &n)
	return s, e
}
func pipePID(conn net.Conn, server bool) (uint32, error) {
	f, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		return 0, errors.New("pipe handle inaccessible")
	}
	var pid uint32
	var e error
	if server {
		e = windows.GetNamedPipeServerProcessId(windows.Handle(f.Fd()), &pid)
	} else {
		e = windows.GetNamedPipeClientProcessId(windows.Handle(f.Fd()), &pid)
	}
	return pid, e
}

const clientPipeAccess = windows.FILE_GENERIC_READ | windows.FILE_WRITE_DATA | windows.FILE_WRITE_ATTRIBUTES

func verifyServer(conn net.Conn, c config) error {
	f, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		return errors.New("pipe handle inaccessible")
	}
	sd, e := windows.GetSecurityInfo(windows.Handle(f.Fd()), windows.SE_KERNEL_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if e != nil {
		return e
	}
	owner, _, e := sd.Owner()
	if e != nil {
		return e
	}
	if owner == nil || owner.String() != "S-1-5-18" {
		got := "<nil>"
		if owner != nil {
			got = owner.String()
		}
		return fmt.Errorf("untrusted remote unlock server (pipe owner %s)", got)
	}

	pid, e := pipePID(conn, true)
	if e != nil {
		return e
	}
	if pid == 0 {
		return errors.New("untrusted remote unlock server (missing server pid)")
	}

	scm, e := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if e != nil {
		return e
	}
	defer windows.CloseServiceHandle(scm)

	svcName, e := windows.UTF16PtrFromString(ServiceName)
	if e != nil {
		return e
	}
	svcHandle, e := windows.OpenService(scm, svcName, windows.SERVICE_QUERY_STATUS|windows.SERVICE_QUERY_CONFIG)
	if e != nil {
		return e
	}
	defer windows.CloseServiceHandle(svcHandle)

	var ssp windows.SERVICE_STATUS_PROCESS
	var needed uint32
	if e = windows.QueryServiceStatusEx(
		svcHandle,
		windows.SC_STATUS_PROCESS_INFO,
		(*byte)(unsafe.Pointer(&ssp)),
		uint32(unsafe.Sizeof(ssp)),
		&needed,
	); e != nil {
		return e
	}
	if ssp.CurrentState != windows.SERVICE_RUNNING || ssp.ProcessId == 0 || ssp.ProcessId != pid {
		return fmt.Errorf("untrusted remote unlock server (service state=%d svc_pid=%d pipe_pid=%d)", ssp.CurrentState, ssp.ProcessId, pid)
	}

	binaryPath, e := queryServiceBinaryPath(svcHandle)
	if e != nil {
		return e
	}
	if !matchServiceBinaryPath(binaryPath, c.ServicePath) {
		return errors.New("untrusted remote unlock server (service binary mismatch)")
	}

	h, e := fileHash(c.ServicePath)
	if e != nil {
		return e
	}
	if !strings.EqualFold(h, c.ServiceHash) {
		return errors.New("remote unlock server changed; reinstall explicitly")
	}
	return nil
}

func queryServiceBinaryPath(svcHandle windows.Handle) (string, error) {
	n := uint32(1024)
	for {
		buf := make([]byte, n)
		cfg := (*windows.QUERY_SERVICE_CONFIG)(unsafe.Pointer(&buf[0]))
		err := windows.QueryServiceConfig(svcHandle, cfg, n, &n)
		if err == nil {
			if cfg.BinaryPathName == nil {
				return "", errors.New("missing service binary path")
			}
			return windows.UTF16PtrToString(cfg.BinaryPathName), nil
		}
		if !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) {
			return "", err
		}
		if n <= uint32(len(buf)) || n > 1<<20 {
			return "", err
		}
	}
}

type Client struct {
	active atomic.Bool
	mode   atomic.Value // string: the mode of the last successful grant
}

var defaultClient = &Client{}

// NewClient shares process-local lease state with the Windows input/capture backends.
func NewClient() *Client       { return defaultClient }
func (c *Client) Active() bool { return c.active.Load() }

// Mode reports the lease mode last granted while the lease is active.
func (c *Client) Mode() string {
	if !c.active.Load() {
		return ""
	}
	m, _ := c.mode.Load().(string)
	return m
}
func (c *Client) call(ctx context.Context, r request) (response, Frame, error) {
	var p response
	if e := r.validate(); e != nil {
		return p, Frame{}, e
	}
	cfg, e := readConfig()
	if e != nil {
		return p, Frame{}, fmt.Errorf("%w: %v", ErrUnavailable, e)
	}
	callCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	conn, e := winio.DialPipeAccess(callCtx, PipeName, clientPipeAccess)
	if e != nil {
		return p, Frame{}, fmt.Errorf("%w: %v", ErrUnavailable, e)
	}
	defer conn.Close()
	deadline, _ := callCtx.Deadline()
	conn.SetDeadline(deadline)
	if e = verifyServer(conn, cfg); e != nil {
		return p, Frame{}, e
	}
	if e = writeMessage(conn, r); e != nil {
		return p, Frame{}, e
	}
	return readResponse(conn)
}
func (c *Client) Status(ctx context.Context) (Status, error) {
	p, _, e := c.call(ctx, request{Command: "status"})
	if e != nil {
		ce := errors.New("no configuration")
		if path := configPath(); path != "" {
			_, ce = os.Stat(path)
		}
		return Status{Installed: ce == nil, Hint: e.Error()}, nil
	}
	if p.Status == nil {
		return Status{}, errors.New("missing service status")
	}
	return *p.Status, nil
}

// Grant opens or renews the service lease in mode ModePointer or ModeFull.
func (c *Client) Grant(ctx context.Context, mode string) error {
	_, _, e := c.call(ctx, request{Command: "grant", Mode: mode})
	if e == nil {
		c.mode.Store(mode)
	}
	c.active.Store(e == nil)
	return e
}

// SendSecureAttention asks the service to send Ctrl+Alt+Del. The service
// requires a live full lease held by this process.
func (c *Client) SendSecureAttention(ctx context.Context) error {
	_, _, e := c.call(ctx, request{Command: "sas"})
	return e
}
func (c *Client) Revoke(ctx context.Context) error {
	c.active.Store(false)
	_, _, e := c.call(ctx, request{Command: "revoke"})
	return e
}
func (c *Client) Inject(ctx context.Context, ev protocol.InputEvent) error {
	_, _, e := c.call(ctx, request{Command: "input", Event: &ev})
	return e
}
func (c *Client) Capture(ctx context.Context, w, h int, monitorIndex ...int) (Frame, error) {
	index := 0
	if len(monitorIndex) > 0 {
		index = monitorIndex[0]
	}
	_, f, e := c.call(ctx, request{Command: "capture", Width: w, Height: h, MonitorIndex: index})
	return f, e
}
func (c *Client) Install(ctx context.Context) error { return elevatedSetup(ctx, false) }
func (c *Client) Uninstall(ctx context.Context) error {
	c.active.Store(false)
	return elevatedSetup(ctx, true)
}
func elevatedSetup(ctx context.Context, uninstall bool) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	exe, e := os.Executable()
	if e != nil {
		return e
	}
	script := filepath.Join(filepath.Dir(exe), "Install-RemoteUnlock.ps1")
	if _, e = os.Stat(script); e != nil {
		return errors.New("remote unlock installer is missing from this package")
	}
	// The user-visible PowerShell script requests UAC itself. No shell interpolation or remote command is accepted.
	args := []string{"-NoProfile", "-ExecutionPolicy", "Bypass", "-File", script}
	if uninstall {
		args = append(args, "-Uninstall")
	}
	system, e := windows.GetSystemDirectory()
	if e != nil {
		return e
	}
	cmd := exec.CommandContext(ctx, filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe"), args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, e := cmd.CombinedOutput()
	if e != nil {
		return fmt.Errorf("remote unlock setup: %w: %s", e, strings.TrimSpace(string(out)))
	}
	return nil
}

// NeedsSecureDesktop reports access denial on the current input desktop. It does
// not open or switch the secure desktop; only the installed SYSTEM worker can.
func NeedsSecureDesktop() bool {
	h, _, _ := openInputDesktop.Call(0, 0, 0x01)
	if h == 0 {
		return true
	}
	closeDesktop.Call(h)
	return false
}
