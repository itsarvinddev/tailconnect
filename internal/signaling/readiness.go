package signaling

import (
	"context"
	"fmt"
	"net/http"
	"os/exec"
	"runtime"
	"strings"

	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/linuxdistro"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

func (s *Server) handleSystemReadiness(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.BuildSystemReadiness(r.Context()))
}

func (s *Server) BuildSystemReadiness(ctx context.Context) protocol.SystemReadinessResponse {
	checks := make([]protocol.ReadinessCheck, 0, 5)

	if s.capturer != nil {
		caps := s.capturer.Capabilities(ctx)
		detail := fmt.Sprintf("%s (%s)", caps.Backend, caps.DisplayServer)
		if len(caps.HardwareEncoders) > 0 {
			detail += " · " + strings.Join(caps.HardwareEncoders, ", ")
		}
		guidance := ""
		if !caps.CaptureReady {
			guidance = caps.PermissionsHint
		}
		checks = append(checks, protocol.ReadinessCheck{
			ID:       "screen_capture",
			Title:    "Native Screen Capture",
			Ready:    caps.CaptureReady,
			Required: true,
			Detail:   detail,
			Guidance: guidance,
		})

		audioDetail := caps.AudioBackend
		if audioDetail == "" {
			audioDetail = "unavailable"
		}
		if caps.AudioExclusionMode != "" {
			audioDetail += " · " + caps.AudioExclusionMode
		}
		audioGuidance := ""
		if !caps.AudioReady {
			switch runtime.GOOS {
			case "darwin":
				audioGuidance = macAudioGuidance(caps.AudioBackend)
			case "windows":
				audioGuidance = "Install VB-Cable (or enable Stereo Mix) to share Windows desktop audio."
			default:
				audioGuidance = "Desktop audio needs PipeWire with pactl and ffmpeg. " + linuxdistro.Detect().InstallHint(linuxdistro.FFmpeg, linuxdistro.PulseTools)
			}
		}
		checks = append(checks, protocol.ReadinessCheck{
			ID:       "desktop_audio",
			Title:    "Desktop Audio & Echo Exclusion",
			Ready:    caps.AudioReady,
			Required: false,
			Detail:   audioDetail,
			Guidance: audioGuidance,
		})
	}

	inBackend, inReady, inHint := input.ProbeInjector(s.injector)
	checks = append(checks, protocol.ReadinessCheck{
		ID:       "remote_hid",
		Title:    "Remote Mouse & Keyboard Control",
		Ready:    inReady,
		Required: false,
		Detail:   inBackend,
		Guidance: inHint,
	})

	clipReady, clipDetail, clipGuidance := probeClipboardReadiness(s.clipboardSyncer != nil)
	checks = append(checks, protocol.ReadinessCheck{
		ID:       "clipboard_sync",
		Title:    "Two-Way OS Clipboard Sync",
		Ready:    clipReady,
		Required: false,
		Detail:   clipDetail,
		Guidance: clipGuidance,
	})

	nodeSt := s.currentNodeStatus()
	tailnetReady := nodeSt.Ready
	tailnetDetail := nodeSt.Mode
	if nodeSt.MagicDNSName != "" {
		tailnetDetail = nodeSt.MagicDNSName
		if len(nodeSt.TailnetIPs) > 0 {
			tailnetDetail += " (" + nodeSt.TailnetIPs[0] + ")"
		}
	}
	tailnetGuidance := ""
	if !tailnetReady {
		if nodeSt.AuthURL != "" {
			tailnetGuidance = "Sign in to Tailscale so your other devices can find this computer."
		} else {
			tailnetGuidance = "Tailscale isn't connected. Check the internet connection, then sign in from the Home screen."
		}
	}
	checks = append(checks, protocol.ReadinessCheck{
		ID:       "tailnet_transport",
		Title:    "Tailscale Mesh Transport",
		Ready:    tailnetReady,
		Required: true,
		Detail:   tailnetDetail,
		Guidance: tailnetGuidance,
	})

	allReady := true
	for _, c := range checks {
		if !c.Ready {
			allReady = false
			break
		}
	}

	return protocol.SystemReadinessResponse{
		HostOS:      runtime.GOOS + "/" + runtime.GOARCH,
		PanicHotkey: input.DefaultPanicHotkey().String(),
		AllReady:    allReady,
		Checks:      checks,
	}
}

func macAudioGuidance(backend string) string {
	// ScreenCaptureKit records sound itself, so it needs no driver, only Screen Recording.
	if strings.HasPrefix(backend, "screencapturekit") {
		return "Computer sound works once Screen & System Audio Recording is allowed."
	}
	return "Install BlackHole 2ch (or another loopback audio driver) to share this Mac's sound."
}

func probeClipboardReadiness(enabled bool) (ready bool, detail, guidance string) {
	if !enabled {
		return false, "disabled", "Platform clipboard syncer is not configured."
	}
	switch runtime.GOOS {
	case "darwin":
		_, pbpasteErr := exec.LookPath("pbpaste")
		if pbpasteErr == nil {
			return true, "pbcopy/pbpaste", ""
		}
		return false, "pbpaste missing", "macOS pbcopy/pbpaste tools are required for host clipboard sync."
	case "windows":
		return true, "win32-clipboard", ""
	default:
		if _, err := exec.LookPath("wl-paste"); err == nil {
			return true, "wl-clipboard (Wayland)", ""
		}
		if _, err := exec.LookPath("xclip"); err == nil {
			return true, "xclip (X11)", ""
		}
		if _, err := exec.LookPath("xsel"); err == nil {
			return true, "xsel (X11)", ""
		}
		return false, "missing wl-clipboard/xclip", "Install wl-clipboard (Wayland) or xclip (X11) for automatic host clipboard sync."
	}
}
