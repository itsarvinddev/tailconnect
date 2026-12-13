package files

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// DestinationEnvVar lists the drop zones a host allows completed transfers to
// be delivered into. Comma-separated; "none" (or an empty value) keeps every
// transfer in the staging directory, which is the historical behaviour.
const DestinationEnvVar = "TAILASSIST_TRANSFER_DESTINATIONS"

// ResolveDestinationDirs maps the enabled drop zones onto concrete directories.
//
// A zone is only reported when its directory can actually be resolved, so a
// headless host with no Desktop simply offers Downloads. Nothing is created
// here; Deliver creates the leaf directory lazily.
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

// parseDestinationAllowList returns the set of enabled destinations. An unset
// variable enables every zone; an explicitly empty value or "none" disables
// delivery entirely.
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

// clipboardStagingDir returns a short-lived per-user directory used to hand
// delivered files to the OS pasteboard.
func clipboardStagingDir() string {
	switch runtime.GOOS {
	case "windows":
		if base := os.Getenv("LOCALAPPDATA"); base != "" {
			return filepath.Join(base, "Temp", "TailAssistClipboard")
		}
	case "darwin":
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, "Library", "Caches", "TailAssist", "Clipboard")
		}
	default:
		if base := os.Getenv("XDG_RUNTIME_DIR"); base != "" {
			return filepath.Join(base, "tailassist-clipboard")
		}
	}
	if base, err := os.UserCacheDir(); err == nil && base != "" {
		return filepath.Join(base, "tailassist", "clipboard")
	}
	if base := os.TempDir(); base != "" {
		return filepath.Join(base, "tailassist-clipboard")
	}
	return ""
}
