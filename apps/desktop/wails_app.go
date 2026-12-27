//go:build wails

package main

import (
	"fmt"
	"os"
)

func main() {
	if err := runDesktopShell(os.Args[1:], desktopShellOptions{
		ShellName:       "wails-runtime",
		AutoOpenBrowser: false,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "tailconnect-desktop (wails): %v\n", err)
		os.Exit(1)
	}
}
