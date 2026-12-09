//go:build wails

// Wails v3 native desktop entrypoint blueprint.
//
// Milestone 4 adds github.com/wailsapp/wails/v3 to go.mod and replaces the
// placeholder main below with application.New(...) serving internal/webui.Handler()
// inside a native OS WebView with system tray and global panic-cut bindings.
package main

import (
	"fmt"
	"os"

	"github.com/itsarvinddev/tailassist/internal/config"
)

func main() {
	cfg, err := config.LoadFromEnv()
	if err != nil {
		fmt.Fprintf(os.Stderr, "tailassist-desktop (wails): %v\n", err)
		os.Exit(1)
	}
	_ = NewDesktopApp(cfg)
	fmt.Println("TailAssist Wails v3 native shell blueprint — wire github.com/wailsapp/wails/v3 in Milestone 4.")
}
