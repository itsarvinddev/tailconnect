package files

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const DestinationEnvVar = "TAILCONNECT_TRANSFER_DESTINATIONS"

func ResolveDestinationDirs() DestinationDirs {
	enabled := parseDestinationAllowList(os.LookupEnv(DestinationEnvVar))
	if len(enabled) == 0 {
		return DestinationDirs{}
	}

	home, homeErr := os.UserHomeDir()
	var dirs DestinationDirs
	if homeErr == nil && home != "" {
		if enabled[DestinationDownloads] {
			dirs.Downloads = filepath.Join(home, "Downloads")
		}
		if enabled[DestinationDesktop] {
			dirs.Desktop = filepath.Join(home, "Desktop")
		}
	}
	if enabled[DestinationClipboard] {
		if dir := clipboardStagingDir(); dir != "" {
			dirs.Clipboard = dir
			if enabled[DestinationWindow] {
				dirs.Window = dir
			}
		}
	}
	return dirs
}

func parseDestinationAllowList(raw string, present bool) map[Destination]bool {
	out := make(map[Destination]bool, 4)
	if !present {
		return map[Destination]bool{
			DestinationDownloads: true,
			DestinationDesktop:   true,
			DestinationClipboard: true,
			DestinationWindow:    true,
		}
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "none") {
		return out
	}
	for _, part := range strings.Split(trimmed, ",") {
		dest, err := ParseDestination(part)
		if err != nil {
			continue
		}
		out[dest] = true
	}
	return out
}

func clipboardStagingDir() string {
	switch runtime.GOOS {
	case "windows":
		if base := os.Getenv("LOCALAPPDATA"); base != "" {
			return filepath.Join(base, "Temp", "TailConnectClipboard")
		}
	case "darwin":
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, "Library", "Caches", "TailConnect", "Clipboard")
		}
	default:
		if base := os.Getenv("XDG_RUNTIME_DIR"); base != "" {
			return filepath.Join(base, "tailconnect-clipboard")
		}
	}
	if base, err := os.UserCacheDir(); err == nil && base != "" {
		return filepath.Join(base, "tailconnect", "clipboard")
	}
	if base := os.TempDir(); base != "" {
		return filepath.Join(base, "tailconnect-clipboard")
	}
	return ""
}
