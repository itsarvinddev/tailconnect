//go:build !wails

package main

import (
	"fmt"
	"os"
	"runtime"

	"github.com/itsarvinddev/tailconnect/internal/appname"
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
		fmt.Fprintf(os.Stderr, "%s: %v\n", appname.Local("tailconnect-desktop"), err)
		os.Exit(1)
	}
}
