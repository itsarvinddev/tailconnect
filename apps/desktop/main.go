//go:build !wails

package main

import (
	"fmt"
	"os"
	"runtime"
)

func main() {
	shell := "browser-fallback"
	if runtime.GOOS == "windows" {
		shell = "windows"
	}
	if err := runDesktopShell(os.Args[1:], desktopShellOptions{
		ShellName:       shell,
		AutoOpenBrowser: true,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "tailassist-desktop: %v\n", err)
		os.Exit(1)
	}
}
