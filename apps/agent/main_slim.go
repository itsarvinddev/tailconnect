//go:build slim_agent

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/itsarvinddev/tailconnect/internal/appname"
	"github.com/itsarvinddev/tailconnect/internal/config"
)

var appVersion = "0.1.0-dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", appname.Local("tailconnect-agent"), err)
		os.Exit(1)
	}
}

func run(args []string) error {
	cfg, err := config.LoadFromEnv()
	if err != nil {
		return err
	}

	if handled, code := runCLI(args, cfg.Addr, appVersion, os.Stdout, os.Stderr); handled {
		if code != 0 {
			os.Exit(code)
		}
		return nil
	}

	desktopBin, err := resolveDesktopBinary()
	if err != nil {
		return err
	}

	if len(args) > 0 && args[0] == "connect" {
		connectArgs := append([]string{"--tailcat-connect"}, args[1:]...)
		return execDesktopDaemon(desktopBin, connectArgs)
	}

	execArgs := buildHeadlessDesktopArgs(args, os.Getenv("TAILCONNECT_MODE"))
	return execDesktopDaemon(desktopBin, execArgs)
}

func resolveDesktopBinary() (string, error) {
	name := "tailconnect-desktop"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		cand := appname.InstalledPath(dir, name)
		if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
			return cand, nil
		}
		if resolved, evalErr := filepath.EvalSymlinks(exe); evalErr == nil {
			cand = appname.InstalledPath(filepath.Dir(resolved), name)
			if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
				return cand, nil
			}
		}
	}
	for _, candidate := range []string{appname.Renamed(name), appname.Original(name)} {
		if found, err := exec.LookPath(candidate); err == nil {
			return found, nil
		}
	}
	return "", fmt.Errorf("sibling %s binary not found (install the full TailConnect package or build the agent without -tags slim_agent)", appname.Renamed(name))
}

func buildHeadlessDesktopArgs(args []string, envMode string) []string {
	out := make([]string, 0, len(args)+2)
	out = append(out, "--headless")
	if !hasDevLocalFlag(args) && strings.TrimSpace(envMode) == "" {
		out = append(out, "--dev-local=true")
	}
	out = append(out, args...)
	return out
}

func hasDevLocalFlag(args []string) bool {
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "--dev-local" || a == "-dev-local" ||
			strings.HasPrefix(a, "--dev-local=") || strings.HasPrefix(a, "-dev-local=") {
			return true
		}
	}
	return false
}
