package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const windowReady = "ready\n"

// Called before session setup, configuration, single-instance probes or any
// listeners. A malformed child command must never fall through to the engine.
func runWindowChild(args []string) (bool, error) {
	if len(args) == 0 {
		// Explorer creates a private console for the packaged console-subsystem
		// executable. Leave inherited terminals and explicit CLI launches alone.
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
	if !strings.HasPrefix(args[0], "--window") {
		return false, nil
	}
	req, valid := parseWindowRequest(args)
	if !valid {
		return true, errors.New("invalid window request")
	}
	return true, runHostWindow(req)
}

func reportWindowReady() {
	_, _ = io.WriteString(os.Stdout, windowReady)
}

// A successful Start only proves that Windows could load our executable.
// The child acknowledges after installing the controller and its handlers.
// Keep waiting for process exit independently so children are always reaped.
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
	// Do not leave a slow child around to pop up over the fallback.
	_ = cmd.Process.Kill()
	return false
}
