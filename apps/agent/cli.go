package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// CLI subcommands. Every one prints plain-text "Key: Value" lines so a human
// or an AI agent can read the result without a JSON parser.
const cliUsage = `TailAssist agent CLI

Usage:
  tailassist-agent [flags]              Start the host daemon
  tailassist-agent status               Host, displays, sessions, peers and hints
  tailassist-agent url                  Print the shareable host URL
  tailassist-agent wake <peer|mac>      Send a Wake-on-LAN magic packet
  tailassist-agent update               Check for and report an available update
  tailassist-agent version              Print the agent version
  tailassist-agent help                 Show this help

Flags for 'wake':
  --broadcast <ip>   Send to this broadcast address instead of auto-detecting

Environment:
  TAILASSIST_ADDR    Local control address (default 127.0.0.1:7443)
`

// runCLI dispatches a subcommand against the already-running local agent.
//
// handled is false when args do not name a subcommand, in which case the caller
// falls through to the daemon flag parsing.
func runCLI(args []string, addr, version string, stdout, stderr io.Writer) (handled bool, exitCode int) {
	if len(args) == 0 {
		return false, 0
	}

	switch args[0] {
	case "status":
		return true, cliStatus(addr, stdout, stderr)
	case "url":
		return true, cliURL(addr, stdout, stderr)
	case "wake":
		return true, cliWake(addr, args[1:], stdout, stderr)
	case "update":
		return true, cliUpdate(addr, stdout, stderr)
	case "version", "--version", "-version":
		fmt.Fprintf(stdout, "Version:  %s\n", version)
		return true, 0
	case "help", "--help", "-h":
		fmt.Fprint(stdout, cliUsage)
		return true, 0
	default:
		// Anything else is a daemon flag; let the flag parser decide.
		return false, 0
	}
}

func cliStatus(addr string, stdout, stderr io.Writer) int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	health, err := fetchJSON[healthDoc](ctx, addr, "/api/health")
	if err != nil {
		fmt.Fprintf(stderr, "Error: TailAssist is not running on %s. Start it first.\n", addr)
		return 1
	}

	fmt.Fprintf(stdout, "Device:   %s\n", firstNonEmpty(health.MachineName, health.Hostname, "TailAssist"))
	fmt.Fprintf(stdout, "Version:  %s\n", health.Version)
	fmt.Fprintf(stdout, "Platform: %s\n", health.HostOS)
	fmt.Fprintf(stdout, "Mode:     %s\n", health.Mode)
	fmt.Fprintf(stdout, "Status:   %s\n", readinessLabel(health))
	fmt.Fprintf(stdout, "Uptime:   %ds\n", health.UptimeSec)
	fmt.Fprintf(stdout, "Rooms:    %d active\n", health.ActiveRooms)

	if url := hostURL(health); url != "" {
		fmt.Fprintf(stdout, "URL:      %s\n", url)
	} else {
		fmt.Fprintf(stdout, "URL:      (unavailable)\n")
	}

	if len(health.TailnetIPs) > 0 {
		fmt.Fprintf(stdout, "Tailnet:  %s\n", strings.Join(health.TailnetIPs, ", "))
	}
	if health.FunnelActive && health.FunnelURL != "" {
		fmt.Fprintf(stdout, "Funnel:   %s\n", health.FunnelURL)
	}

	if transfers, tErr := fetchJSON[destinationsDoc](ctx, addr, "/api/transfers/destinations"); tErr == nil && len(transfers.Destinations) > 0 {
		fmt.Fprintf(stdout, "Drop zones: %s\n", strings.Join(transfers.Destinations, ", "))
	}

	if targets, wErr := fetchJSON[wakeTargetsDoc](ctx, addr, "/api/wake/targets"); wErr == nil {
		fmt.Fprintf(stdout, "Peers:    %d wakeable\n", len(targets.Targets))
		for _, t := range targets.Targets {
			state := "offline"
			if t.Online {
				state = "online"
			}
			fmt.Fprintf(stdout, "  - %s (%s, %s): %s\n", firstNonEmpty(t.Name, t.ID), t.MAC, state, firstNonEmpty(t.Subnet, "unknown subnet"))
		}
	}

	printHints(stdout, health)
	fmt.Fprintf(stdout, "Help:     %s\n", "https://github.com/itsarvinddev/tailassist/blob/main/SKILL.md")
	return 0
}

func cliURL(addr string, stdout, stderr io.Writer) int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	health, err := fetchJSON[healthDoc](ctx, addr, "/api/health")
	if err != nil {
		fmt.Fprintf(stderr, "Error: TailAssist is not running on %s.\n", addr)
		return 1
	}
	url := hostURL(health)
	if url == "" {
		fmt.Fprintln(stderr, "Error: no shareable URL is ready yet (Tailscale HTTPS is not enabled).")
		return 1
	}
	fmt.Fprintln(stdout, url)
	return 0
}

func cliWake(addr string, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(stderr, "Error: wake requires a peer name or MAC address.")
		return 2
	}
	target := args[0]

	broadcast := ""
	for i := 1; i < len(args); i++ {
		if args[i] == "--broadcast" && i+1 < len(args) {
			broadcast = args[i+1]
			i++
		}
	}

	body := map[string]string{}
	if looksLikeMAC(target) {
		body["mac"] = target
	} else {
		body["peer"] = target
	}
	if broadcast != "" {
		body["broadcast"] = broadcast
	}

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	var resp wakeResponseDoc
	if err := postJSON(ctx, addr, "/api/wake", body, &resp); err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	via := resp.Via
	if resp.Relayed {
		via = fmt.Sprintf("%s (relayed)", via)
	}
	fmt.Fprintf(stdout, "Wake packet sent via %s (%s).\n", via, resp.MAC)
	return 0
}

func cliUpdate(addr string, stdout, stderr io.Writer) int {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	var res updateDoc
	if err := getJSON(ctx, addr, "/api/system/update?force=1", &res); err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "Current:  %s\n", res.CurrentVersion)
	if res.Disabled {
		fmt.Fprintln(stdout, "Status:   update checks are disabled")
		return 0
	}
	if res.Error != "" {
		fmt.Fprintf(stdout, "Status:   %s\n", res.Error)
		return 1
	}
	if !res.UpdateAvailable {
		fmt.Fprintln(stdout, "Status:   up to date")
		return 0
	}
	fmt.Fprintf(stdout, "Latest:   %s\n", res.LatestVersion)
	fmt.Fprintf(stdout, "Artifact: %s\n", res.ArtifactName)
	fmt.Fprintf(stdout, "SHA-256:  %s\n", res.ArtifactSHA256)
	fmt.Fprintf(stdout, "Download: %s\n", res.DownloadURL)
	return 0
}

// --- wire shapes (kept local so the CLI never imports the server packages) ---

type healthDoc struct {
	Status       string   `json:"status"`
	Version      string   `json:"version"`
	Mode         string   `json:"mode"`
	Hostname     string   `json:"hostname"`
	MachineName  string   `json:"machine_name"`
	HostOS       string   `json:"host_os"`
	InputReady   bool     `json:"input_ready"`
	InputHint    string   `json:"input_hint"`
	CaptureReady *bool    `json:"capture_ready"`
	AudioReady   *bool    `json:"audio_ready"`
	CaptureHint  string   `json:"capture_hint"`
	TailnetReady bool     `json:"tailnet_ready"`
	FunnelActive bool     `json:"funnel_active"`
	FunnelURL    string   `json:"funnel_url"`
	MagicDNSName string   `json:"magic_dns_name"`
	TailnetIPs   []string `json:"tailnet_ips"`
	AuthURL      string   `json:"auth_url"`
	ActiveRooms  int      `json:"active_rooms"`
	UptimeSec    int64    `json:"uptime_sec"`
	HTTPSEnabled bool     `json:"-"`
	Capabilities struct {
		HTTPSEnabled bool `json:"https_enabled"`
	} `json:"capabilities"`
}

type destinationsDoc struct {
	Destinations []string `json:"destinations"`
}

type wakeTargetsDoc struct {
	Targets []struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		MAC       string `json:"mac"`
		Subnet    string `json:"subnet"`
		Online    bool   `json:"online"`
		Broadcast string `json:"broadcast"`
	} `json:"targets"`
}

type wakeResponseDoc struct {
	OK      bool   `json:"ok"`
	MAC     string `json:"mac"`
	Via     string `json:"via"`
	Relayed bool   `json:"relayed"`
}

type updateDoc struct {
	CurrentVersion  string `json:"current_version"`
	LatestVersion   string `json:"latest_version"`
	UpdateAvailable bool   `json:"update_available"`
	ArtifactName    string `json:"artifact_name"`
	ArtifactSHA256  string `json:"artifact_sha256"`
	DownloadURL     string `json:"download_url"`
	Disabled        bool   `json:"disabled"`
	Error           string `json:"error"`
}

type errorDoc struct {
	Error string `json:"error"`
	Code  string `json:"code"`
}

// --- helpers ---

func hostURL(h healthDoc) string {
	if h.MagicDNSName == "" {
		return ""
	}
	scheme := "http"
	if h.Capabilities.HTTPSEnabled {
		scheme = "https"
	}
	return fmt.Sprintf("%s://%s", scheme, h.MagicDNSName)
}

func readinessLabel(h healthDoc) string {
	if h.AuthURL != "" {
		return "Action required (Tailscale login pending)"
	}
	if !h.InputReady || (h.CaptureReady != nil && !*h.CaptureReady) {
		return "Action required"
	}
	if !h.TailnetReady && h.Mode != "dev-local" {
		return "Action required"
	}
	return "Ready"
}

// printHints lists only genuine blockers. A readiness hint that merely
// confirms a working subsystem would otherwise make a healthy host look like
// it needs attention.
func printHints(out io.Writer, h healthDoc) {
	var hints []string
	if h.AuthURL != "" {
		hints = append(hints, "Finish Tailscale login: "+h.AuthURL)
	}
	if h.CaptureReady != nil && !*h.CaptureReady && h.CaptureHint != "" {
		hints = append(hints, h.CaptureHint)
	}
	if !h.InputReady && h.InputHint != "" {
		hints = append(hints, h.InputHint)
	}
	if !h.TailnetReady && h.Mode != "dev-local" {
		hints = append(hints, "Connect Tailscale and enable HTTPS certificates in the admin console.")
	}
	if h.MagicDNSName != "" && !h.Capabilities.HTTPSEnabled {
		hints = append(hints, "Enable HTTPS certificates at https://login.tailscale.com/admin/dns for a trusted https:// URL.")
	}
	if len(hints) == 0 {
		return
	}
	fmt.Fprintln(out, "Action required:")
	sort.Strings(hints)
	for _, hint := range hints {
		fmt.Fprintf(out, "  - %s\n", hint)
	}
}

func looksLikeMAC(s string) bool {
	return len(s) == 17 && strings.Count(s, ":") == 5
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func baseURL(addr string) string {
	if strings.HasPrefix(addr, "http://") || strings.HasPrefix(addr, "https://") {
		return strings.TrimSuffix(addr, "/")
	}
	return "http://" + addr
}

func fetchJSON[T any](ctx context.Context, addr, path string) (T, error) {
	var out T
	err := getJSON(ctx, addr, path, &out)
	return out, err
}

func getJSON(ctx context.Context, addr, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL(addr)+path, nil)
	if err != nil {
		return err
	}
	return doJSON(req, out)
}

func postJSON(ctx context.Context, addr, path string, body any, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL(addr)+path, strings.NewReader(string(raw)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return doJSON(req, out)
}

func doJSON(req *http.Request, out any) error {
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		var e errorDoc
		if json.Unmarshal(raw, &e) == nil && e.Error != "" {
			return errors.New(e.Error)
		}
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}
