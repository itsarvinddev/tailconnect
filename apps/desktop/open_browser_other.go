//go:build !windows

package main

import "syscall"

func openDefaultBrowserNative(string) bool {
	return false
}

func openAppWindowNative(string) bool {
	return false
}

func browserCmdSysProcAttr() *syscall.SysProcAttr {
	return nil
}

func runWindowChild([]string) (bool, error) {
	return false, nil
}
