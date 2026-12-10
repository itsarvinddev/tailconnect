//go:build !wails

// Command tailassist-desktop runs the desktop shell fallback when compiled
// without the Wails v3 native WebView tag (`-tags wails`).
package main

import (
	"fmt"
	"os"
)

func main() {
	if err := runDesktopShell(os.Args[1:], desktopShellOptions{
		ShellName:       "browser-fallback",
		AutoOpenBrowser: true,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "tailassist-desktop: %v\n", err)
		os.Exit(1)
	}
}
