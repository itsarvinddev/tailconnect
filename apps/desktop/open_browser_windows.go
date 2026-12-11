//go:build windows

package main

import (
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	shell32DLL        = windows.NewLazySystemDLL("shell32.dll")
	ole32DLL          = windows.NewLazySystemDLL("ole32.dll")
	procShellExecuteW = shell32DLL.NewProc("ShellExecuteW")
	procCoInitEx      = ole32DLL.NewProc("CoInitializeEx")
	procCoUninit      = ole32DLL.NewProc("CoUninitialize")
)

const (
	swShowNormal          = 1
	coInitApartmentThread = 0x2
	coInitDisableOLE1DDE  = 0x4
)

// openDefaultBrowserNative launches url via Win32 ShellExecuteW so Windows
// directly honors the user's configured default HTTPS browser (UserChoice)
// with no console window flash or rundll32 wrapper quirks.
func openDefaultBrowserNative(targetURL string) bool {
	verb, err := syscall.UTF16PtrFromString("open")
	if err != nil {
		return false
	}
	file, err := syscall.UTF16PtrFromString(targetURL)
	if err != nil {
		return false
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hr, _, _ := procCoInitEx.Call(0, coInitApartmentThread|coInitDisableOLE1DDE)
	if hr == 0 || hr == 1 {
		defer procCoUninit.Call()
	}
	ret, _, _ := procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(file)),
		0,
		0,
		uintptr(swShowNormal),
	)
	return ret > 32
}

func browserCmdSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
}
