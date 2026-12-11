package signaling

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type openSettingsRequest struct {
	Pane string `json:"pane"`
}

type openSettingsResponse struct {
	Opened bool   `json:"opened"`
	Pane   string `json:"pane"`
	Target string `json:"target,omitempty"`
}

// resolveSystemSettingsCommand returns the OS command and arguments to open a
// specific system privacy/permissions pane directly from the host app.
func resolveSystemSettingsCommand(goos, pane string, lookPath func(string) (string, error)) (string, []string, string) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	norm := strings.ToLower(strings.TrimSpace(pane))
	if norm == "" {
		norm = "accessibility"
	}

	switch goos {
	case "darwin":
		var target string
		switch norm {
		case "accessibility":
			target = "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility"
		case "screen_recording", "screen", "capture":
			target = "x-apple.systempreferences:com.apple.preference.security?Privacy_ScreenCapture"
		case "microphone", "mic", "audio":
			target = "x-apple.systempreferences:com.apple.preference.security?Privacy_Microphone"
		case "camera", "cam":
			target = "x-apple.systempreferences:com.apple.preference.security?Privacy_Camera"
		default:
			target = "x-apple.systempreferences:com.apple.preference.security"
		}
		if bin, err := lookPath("open"); err == nil {
			return bin, []string{target}, target
		}
		return "/usr/bin/open", []string{target}, target

	case "windows":
		target := "ms-settings:privacy"
		switch norm {
		case "microphone", "mic", "audio":
			target = "ms-settings:privacy-microphone"
		case "camera", "cam":
			target = "ms-settings:privacy-webcam"
		}
		if bin, err := lookPath("rundll32"); err == nil {
			return bin, []string{"url.dll,FileProtocolHandler", target}, target
		}
		return "rundll32", []string{"url.dll,FileProtocolHandler", target}, target

	default:
		// Linux desktop environments (GNOME Control Center or KDE System Settings).
		if bin, err := lookPath("gnome-control-center"); err == nil {
			panel := "privacy"
			if norm == "accessibility" {
				panel = "universal-access"
			}
			return bin, []string{panel}, "gnome-control-center " + panel
		}
		if bin, err := lookPath("systemsettings"); err == nil {
			return bin, nil, "systemsettings"
		}
		return "", nil, ""
	}
}

// triggerDarwinAccessibilityPrompt asks TailAssist.app itself (over its Unix
// HID socket so macOS registers dev.itsarvind.tailassist in TCC Accessibility)
// to show the native prompt before opening System Settings.
func triggerDarwinAccessibilityPrompt() {
	if runtime.GOOS != "darwin" {
		return
	}
	sockPath := strings.TrimSpace(os.Getenv("TAILASSIST_DARWIN_HID_SOCK"))
	if sockPath == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			cand := filepath.Join(home, "Library", "Caches", "TailAssist", "hid.sock")
			if _, statErr := os.Stat(cand); statErr == nil {
				sockPath = cand
			}
		}
	}
	if sockPath != "" {
		if conn, err := net.DialTimeout("unix", sockPath, 600*time.Millisecond); err == nil {
			_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
			_, _ = conn.Write([]byte("{\"kind\":\"prompt\"}\n"))
			_, _ = bufio.NewReader(conn).ReadString('\n')
			_ = conn.Close()
			return
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	helper := filepath.Join(filepath.Dir(exe), "tailassist-hid")
	if info, statErr := os.Stat(helper); statErr != nil || info.IsDir() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, helper, "--prompt").Start()
}

// triggerDarwinScreenRecordingPrompt asks TailAssist.app itself (over capture.sock)
// to call SCShareableContent + CGRequestScreenCaptureAccess so macOS registers
// dev.itsarvind.tailassist under Screen & System Audio Recording reliably.
func triggerDarwinScreenRecordingPrompt() {
	if runtime.GOOS != "darwin" {
		return
	}
	sockPath := strings.TrimSpace(os.Getenv("TAILASSIST_DARWIN_CAPTURE_SOCK"))
	if sockPath == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			cand := filepath.Join(home, "Library", "Caches", "TailAssist", "capture.sock")
			if _, statErr := os.Stat(cand); statErr == nil {
				sockPath = cand
			}
		}
	}
	if sockPath == "" {
		return
	}
	if conn, err := net.DialTimeout("unix", sockPath, 600*time.Millisecond); err == nil {
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		_, _ = conn.Write([]byte("{\"kind\":\"request_screen\"}\n"))
		_, _ = bufio.NewReader(conn).ReadString('\n')
		_ = conn.Close()
	}
}

// handleOpenSystemSettings opens the exact OS System Settings privacy pane
// (e.g. macOS Privacy & Security -> Accessibility or Screen Recording) directly
// on the host machine. Host-only (never registered on guestMux).
func (s *Server) handleOpenSystemSettings(w http.ResponseWriter, r *http.Request) {
	if !s.requireHostAccess(w, r) {
		return
	}
	if isStateChangingMethod(r.Method) && !requireJSONContentType(w, r) {
		return
	}
	var req openSettingsRequest
	_ = decodeOptionalJSON(r.Body, &req)
	pane := strings.ToLower(strings.TrimSpace(req.Pane))
	if pane == "" {
		pane = "accessibility"
	}

	if runtime.GOOS == "darwin" {
		switch pane {
		case "accessibility":
			triggerDarwinAccessibilityPrompt()
		case "screen_recording", "screen", "capture":
			triggerDarwinScreenRecordingPrompt()
		}
	}

	bin, args, target := resolveSystemSettingsCommand(runtime.GOOS, pane, exec.LookPath)
	if bin == "" {
		writeError(w, http.StatusNotImplemented, "settings_open_unsupported", "no OS settings launcher found on this host")
		return
	}

	cmd := exec.Command(bin, args...)
	if err := cmd.Start(); err != nil {
		writeError(w, http.StatusInternalServerError, "settings_open_failed", err.Error())
		return
	}
	go func() { _ = cmd.Wait() }()

	writeJSON(w, http.StatusOK, openSettingsResponse{
		Opened: true,
		Pane:   pane,
		Target: target,
	})
}
