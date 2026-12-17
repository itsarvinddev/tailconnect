package main

import (
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const windowReady = "ready\n"

func runWindowChild(args []string) (bool, error) {
	if len(args) == 0 {
		// Windows Explorer allocates a dedicated console (process count 1) for console-subsystem binaries; detach it while preserving inherited terminals.
		if shouldAutoOpenBrowser(false, os.Getenv) {
			kernel := windows.NewLazySystemDLL("kernel32.dll")
			var pid uint32
			count, _, _ := kernel.NewProc("GetConsoleProcessList").Call(uintptr(unsafe.Pointer(&pid)), 1)
			if count == 1 && pid == windows.GetCurrentProcessId() {
				kernel.NewProc("FreeConsole").Call()
			}
		}
		return false, nil
	}
	req, isChild, err := parseWindowChildArgs(args)
	if !isChild {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	return true, runHostWindow(req)
}

func reportWindowReady() {
	_, _ = io.WriteString(os.Stdout, windowReady)
}

func startWindowChild(args []string) bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		return false
	}
	defer reader.Close()
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	cmd.Stdout = writer
	err = cmd.Start()
	writer.Close()
	if err != nil {
		return false
	}
	go func() { _ = cmd.Wait() }()
	ready := make(chan bool, 1)
	go func() {
		var buf [len(windowReady)]byte
		_, err := io.ReadFull(reader, buf[:])
		ready <- err == nil && string(buf[:]) == windowReady
	}()
	select {
	case ok := <-ready:
		if ok {
			return true
		}
	case <-time.After(6 * time.Second):
	}
	_ = cmd.Process.Kill()
	return false
}
