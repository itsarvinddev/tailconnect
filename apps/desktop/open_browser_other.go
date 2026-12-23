//go:build !windows

package main

import (
	"runtime"
	"syscall"
)

func openDefaultBrowserNative(string) bool {
	return false
}

func openAppWindowNative(string) bool {
	return false
}

func browserCmdSysProcAttr() *syscall.SysProcAttr {
	if runtime.GOOS == "linux" {
		return &syscall.SysProcAttr{Setsid: true}
	}
	return nil
}

func runWindowChild([]string) (bool, error) {
	return false, nil
}
