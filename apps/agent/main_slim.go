//go:build slim_agent

// Command tailassist-agent (slim packaged build) handles all CLI subcommands
// directly in-process without linking embedded tsnet/WebRTC/WebUI, and delegates
// headless daemon launches to the sibling tailassist-desktop binary. This keeps
// tailassist-agent a real, code-signed executable while cutting release package
// size roughly in half.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/itsarvinddev/tailconnect/internal/config"
)

var appVersion = "0.1.0-dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "tailassist-agent: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	cfg, err := config.LoadFromEnv()
	if err != nil {
		return err
	}

	// Subcommands run completely in-process against the local HTTP API.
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

	execArgs := buildHeadlessDesktopArgs(args, os.Getenv("TAILASSIST_MODE"))
	return execDesktopDaemon(desktopBin, execArgs)
}

func resolveDesktopBinary() (string, error) {
	name := "tailassist-desktop"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		cand := filepath.Join(dir, name)
		if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
			return cand, nil
		}
		if resolved, evalErr := filepath.EvalSymlinks(exe); evalErr == nil {
			cand = filepath.Join(filepath.Dir(resolved), name)
			if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
				return cand, nil
			}
		}
	}
	if found, err := exec.LookPath(name); err == nil {
		return found, nil
	}
	return "", fmt.Errorf("sibling %s binary not found (install the full TailConnect package or build tailassist-agent without -tags slim_agent)", name)
}

func buildHeadlessDesktopArgs(args []string, envMode string) []string {
	out := make([]string, 0, len(args)+2)
	out = append(out, "--headless")
	if !hasDevLocalFlag(args) && strings.TrimSpace(envMode) == "" {
		// Preserve standalone tailassist-agent's default dev-local mode when
		// neither --dev-local nor TAILASSIST_MODE was explicitly specified.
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
