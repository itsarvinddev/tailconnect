package signaling

import (
	"errors"
	"mime"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"unicode"
)

type openExternalURLRequest struct {
	URL string `json:"url"`
}

type openExternalURLResponse struct {
	Opened bool   `json:"opened"`
	URL    string `json:"url"`
}

// validateExternalBrowserURL enforces that POST /api/system/open-url only opens
// safe HTTPS Tailscale login/admin URLs (or the node's own active AuthURL,
// supporting custom Headscale control servers without creating an arbitrary
// URL-execution sink).
func validateExternalBrowserURL(rawURL, activeAuthURL string) (string, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", errors.New("url is required")
	}
	if strings.ContainsAny(trimmed, "\"'\\<>`") {
		return "", errors.New("url contains disallowed shell or markup characters")
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			return "", errors.New("url must not contain whitespace or control characters")
		}
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", errors.New("invalid url")
	}
	if parsed.User != nil {
		return "", errors.New("url must not contain userinfo")
	}
	scheme := strings.ToLower(parsed.Scheme)
	host := strings.ToLower(parsed.Hostname())
	if host == "" {
		return "", errors.New("url host is required")
	}

	// Exact match against the embedded node's active Tailscale/Headscale AuthURL.
	if active := strings.TrimSpace(activeAuthURL); active != "" && trimmed == active {
		if scheme == "https" || scheme == "http" {
			return trimmed, nil
		}
		return "", errors.New("auth url must use http or https")
	}

	if scheme != "https" {
		return "", errors.New("only https Tailscale URLs are allowed")
	}
	if host == "tailscale.com" || (strings.HasSuffix(host, ".tailscale.com") && !strings.HasPrefix(host, ".") && !strings.Contains(host, "..")) {
		return trimmed, nil
	}
	return "", errors.New("url host is not an allowed Tailscale domain")
}

// resolveDefaultBrowserCommand returns the OS command that opens url in the
// user's configured default web browser (never a hardcoded Chromium binary or
// TailAssist's isolated --app profile).
func resolveDefaultBrowserCommand(goos, targetURL string, lookPath func(string) (string, error)) (string, []string) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	switch goos {
	case "darwin":
		if bin, err := lookPath("open"); err == nil {
			return bin, []string{targetURL}
		}
		return "/usr/bin/open", []string{targetURL}
	case "windows":
		if bin, err := lookPath("rundll32"); err == nil {
			return bin, []string{"url.dll,FileProtocolHandler", targetURL}
		}
		return "rundll32", []string{"url.dll,FileProtocolHandler", targetURL}
	default:
		if bin, err := lookPath("xdg-open"); err == nil {
			return bin, []string{targetURL}
		}
		if bin, err := lookPath("gio"); err == nil {
			return bin, []string{"open", targetURL}
		}
		return "", nil
	}
}

// handleOpenExternalURL opens a verified Tailscale login or admin URL directly
// in the host user's OS default web browser. Host-only (never on guestMux).
func (s *Server) handleOpenExternalURL(w http.ResponseWriter, r *http.Request) {
	if !requireLocalSystemAction(w, r) {
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "json_required", "open-url requires application/json")
		return
	}
	var req openExternalURLRequest
	if err := decodeStrictJSON(http.MaxBytesReader(w, r.Body, 4096), &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	var activeAuthURL string
	if s.node != nil {
		activeAuthURL = s.node.Status().AuthURL
	}
	safeURL, err := validateExternalBrowserURL(req.URL, activeAuthURL)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_url", err.Error())
		return
	}

	if err := openURLInDefaultBrowser(safeURL); err != nil {
		writeError(w, http.StatusInternalServerError, "browser_open_failed", err.Error())
		return
	}

	writeJSON(w, http.StatusOK, openExternalURLResponse{
		Opened: true,
		URL:    safeURL,
	})
}
