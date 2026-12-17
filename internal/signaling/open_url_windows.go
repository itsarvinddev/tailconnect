//go:build windows

package signaling

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	shell32DLL         = windows.NewLazySystemDLL("shell32.dll")
	ole32DLL           = windows.NewLazySystemDLL("ole32.dll")
	procShellExecuteW  = shell32DLL.NewProc("ShellExecuteW")
	procCoInitializeEx = ole32DLL.NewProc("CoInitializeEx")
	procCoUninitialize = ole32DLL.NewProc("CoUninitialize")
)

const (
	swShowNormal            = 1
	coinitApartmentThreaded = 0x2
	coinitDisableOLE1DDE    = 0x4
	comSOK                  = 0
	comSFalse               = 1
	shellExecuteSuccessMin  = 32
	createNoWindowFlag      = 0x08000000
)

func windowsRundll32Path() string {
	root := os.Getenv("SystemRoot")
	if root == "" {
		root = `C:\Windows`
	}
	return filepath.Join(root, "System32", "rundll32.exe")
}

// ShellExecuteW requires STA COM initialization on a locked OS thread and returns a value greater than 32 on success.
func openURLInDefaultBrowser(targetURL string) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hr, _, _ := procCoInitializeEx.Call(0, uintptr(coinitApartmentThreaded|coinitDisableOLE1DDE))
	if hr == comSOK || hr == comSFalse {
		defer procCoUninitialize.Call()
	}

	verb, err := syscall.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	file, err := syscall.UTF16PtrFromString(targetURL)
	if err != nil {
		return err
	}
	ret, _, _ := procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(file)),
		0,
		0,
		uintptr(swShowNormal),
	)
	if ret > shellExecuteSuccessMin {
		return nil
	}
	bin := windowsRundll32Path()
	if _, statErr := os.Stat(bin); statErr != nil {
		return errors.New("no Windows default browser opener available")
	}
	cmd := exec.Command(bin, "url.dll,FileProtocolHandler", targetURL)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindowFlag}
	if startErr := cmd.Start(); startErr != nil {
		return startErr
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
