package signaling

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/appname"
)

type openSettingsRequest struct {
	Pane string `json:"pane"`
}

type openSettingsResponse struct {
	Opened bool   `json:"opened"`
	Pane   string `json:"pane"`
	Target string `json:"target,omitempty"`
}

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

func triggerDarwinAccessibilityPrompt() {
	if runtime.GOOS != "darwin" {
		return
	}
	sockPath := strings.TrimSpace(os.Getenv("TAILCONNECT_DARWIN_HID_SOCK"))
	if sockPath == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			cand := filepath.Join(home, "Library", "Caches", "TailConnect", "hid.sock")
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
	helper := appname.InstalledPath(filepath.Dir(exe), "tailconnect-hid")
	if info, statErr := os.Stat(helper); statErr != nil || info.IsDir() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, helper, "--prompt").Start()
}

func triggerDarwinScreenRecordingPrompt() {
	if runtime.GOOS != "darwin" {
		return
	}
	sockPath := strings.TrimSpace(os.Getenv("TAILCONNECT_DARWIN_CAPTURE_SOCK"))
	if sockPath == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			cand := filepath.Join(home, "Library", "Caches", "TailConnect", "capture.sock")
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

	// GNOME and KDE have no settings pane for input devices, so Linux grants the access itself.
	if runtime.GOOS == "linux" && (pane == "input_access" || pane == "accessibility") && !uinputWritable() {
		switch err := systemInputAccess.grant(r.Context()); {
		case errors.Is(err, errInputAccessCancelled):
			writeError(w, http.StatusConflict, "input_access_cancelled", "The password prompt was closed, so nothing changed.")
		case errors.Is(err, errInputAccessUnavailable):
			writeError(w, http.StatusNotImplemented, "input_access_unavailable", "This computer can't show a password prompt. Follow the Linux setup guide to allow input control.")
		case err != nil:
			writeError(w, http.StatusInternalServerError, "input_access_failed", "Couldn't allow input control. Follow the Linux setup guide instead.")
		default:
			writeJSON(w, http.StatusOK, openSettingsResponse{Opened: true, Pane: "input_access"})
		}
		return
	}

	bin, args, target := resolveSystemSettingsCommand(runtime.GOOS, pane, exec.LookPath)
	if bin == "" {
		writeError(w, http.StatusNotImplemented, "settings_open_unsupported", "Couldn't open system settings on this computer. Open them yourself to allow access.")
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
