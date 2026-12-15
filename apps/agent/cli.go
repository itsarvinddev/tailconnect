package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/display"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

// CLI subcommands. Every one prints plain-text "Key: Value" lines so a human
// or an AI agent can read the result without a JSON parser.
const cliUsage = `TailConnect agent CLI

Usage:
  tailassist-agent [flags]              Start the host daemon
  tailassist-agent status               Host, displays, sessions, peers and hints
  tailassist-agent url                  Print the shareable host URL
  tailassist-agent sessions             Open rooms, their participants and capture state
  tailassist-agent peers                Tailnet peers: OS, online, path and wakeability
  tailassist-agent display list         List host displays and available modes
  tailassist-agent display add --width 1920 --height 1080 [--hidpi] [--hz 60]
  tailassist-agent display remove <id>  Remove a TailConnect virtual display
  tailassist-agent display mode <id> --width 1920 --height 1080 [--hidpi] [--hz 60]
  tailassist-agent display install-driver  Install the optional Windows virtual display driver
  tailassist-agent wake <peer|mac>      Send a Wake-on-LAN magic packet
  tailassist-agent update [--apply]     Check for an update; --apply installs it and restarts
  tailassist-agent secure-desktop [status|install|remove|settings]
  tailassist-agent privacy [status|on|off]
  tailassist-agent direct-network [status|on|off|rotate|revoke-sessions|clear-passphrase]
  tailassist-agent tailcat [status|on|off|rotate|approval|unattended] [--derp-map <url|file>]
  tailassist-agent connect <tc-address> [--addr 127.0.0.1:0] [--derp-map <url>] [--open]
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
	case "sessions":
		return true, cliSessions(addr, args[1:], stdout, stderr)
	case "peers":
		return true, cliPeers(addr, args[1:], stdout, stderr)
	case "display":
		return true, cliDisplay(addr, args[1:], stdout, stderr)
	case "wake":
		return true, cliWake(addr, args[1:], stdout, stderr)
	case "update":
		return true, cliUpdate(addr, args[1:], stdout, stderr)
	case "secure-desktop":
		return true, cliSecureDesktop(addr, args[1:], stdout, stderr)
	case "privacy":
		return true, cliPrivacy(addr, args[1:], stdout, stderr)
	case "direct-network":
		return true, cliDirectNetwork(addr, args[1:], stdout, stderr)
	case "tailcat":
		return true, cliTailcat(addr, args[1:], stdout, stderr)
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
		fmt.Fprintf(stderr, "Error: TailConnect is not running on %s. Start it first.\n", addr)
		return 1
	}

	enrichHealthTransport(ctx, addr, &health)

	fmt.Fprintf(stdout, "Device:   %s\n", firstNonEmpty(health.MachineName, health.Hostname, "TailConnect"))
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

	printStatusDetails(ctx, addr, stdout)

	printHints(stdout, health)
	fmt.Fprintf(stdout, "Help:     %s\n", "https://github.com/itsarvinddev/tailconnect/blob/main/SKILL.md")
	return 0
}

func cliURL(addr string, stdout, stderr io.Writer) int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	health, err := fetchJSON[healthDoc](ctx, addr, "/api/health")
	if err != nil {
		fmt.Fprintf(stderr, "Error: TailConnect is not running on %s.\n", addr)
		return 1
	}
	enrichHealthTransport(ctx, addr, &health)
	url := hostURL(health)
	if url == "" {
		fmt.Fprintln(stderr, "Error: no shareable URL is ready yet; inspect Tailscale status and connectivity.")
		return 1
	}
	fmt.Fprintln(stdout, url)
	return 0
}

func cliSessions(addr string, args []string, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintln(stderr, "Error: sessions takes no arguments.")
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if _, err := fetchJSON[healthDoc](ctx, addr, "/api/health"); err != nil {
		fmt.Fprintf(stderr, "Error: TailConnect is not running on %s. Start it first.\n", addr)
		return 1
	}

	var rooms protocol.ListRoomsResponse
	var capture protocol.CaptureStatusResponse
	var roomsErr, captureErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); roomsErr = getJSON(ctx, addr, "/api/rooms", &rooms) }()
	go func() { defer wg.Done(); captureErr = getJSON(ctx, addr, "/api/capture/status", &capture) }()
	wg.Wait()
	if roomsErr != nil {
		fmt.Fprintf(stderr, "Error: %v\n", roomsErr)
		return 1
	}

	captureLine := ""
	if captureErr == nil {
		captureLine = "stopped"
		if capture.Streaming {
			captureLine = "streaming"
			if capture.ActiveCodec != "" {
				captureLine += ", " + capture.ActiveCodec
			}
		}
	}

	open := make([]protocol.Room, 0, len(rooms.Rooms))
	for _, r := range rooms.Rooms {
		if !r.Closed {
			open = append(open, r)
		}
	}
	fmt.Fprintf(stdout, "Sessions: %d open\n", len(open))
	for _, r := range open {
		fmt.Fprintln(stdout)
		fmt.Fprintf(stdout, "Session:  %s\n", r.ID)
		if title := strings.TrimSpace(r.Title); title != "" {
			fmt.Fprintf(stdout, "Name:     %s\n", title)
		}
		fmt.Fprintf(stdout, "Approved: %d\n", r.ApprovedCount)
		fmt.Fprintf(stdout, "Pending:  %d\n", r.PendingCount)
		if captureLine != "" {
			fmt.Fprintf(stdout, "Capture:  %s\n", captureLine)
		}
	}
	return 0
}

func cliPeers(addr string, args []string, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintln(stderr, "Error: peers takes no arguments.")
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := fetchJSON[healthDoc](ctx, addr, "/api/health"); err != nil {
		fmt.Fprintf(stderr, "Error: TailConnect is not running on %s. Start it first.\n", addr)
		return 1
	}

	var peers protocol.TailnetPeersResponse
	var targets wakeTargetsDoc
	var peersErr, targetsErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); peersErr = getJSON(ctx, addr, "/api/tailnet/peers", &peers) }()
	go func() { defer wg.Done(); targetsErr = getJSON(ctx, addr, "/api/wake/targets", &targets) }()
	wg.Wait()
	if peersErr != nil {
		fmt.Fprintf(stderr, "Error: %v\n", peersErr)
		return 1
	}

	wakeable := make(map[string]bool)
	if targetsErr == nil {
		for _, t := range targets.Targets {
			if strings.TrimSpace(t.MAC) == "" {
				continue
			}
			for _, key := range []string{t.ID, t.DNS} {
				if k := peerMatchKey(key); k != "" {
					wakeable[k] = true
				}
			}
		}
	}

	fmt.Fprintf(stdout, "Peers: %d\n", len(peers.Peers))
	for _, p := range peers.Peers {
		fields := make([]string, 0, 4)
		if os := strings.TrimSpace(p.OS); os != "" {
			fields = append(fields, os)
		}
		if p.Online {
			fields = append(fields, "online")
		} else {
			fields = append(fields, "offline")
		}
		switch {
		case p.DirectAddr != "":
			fields = append(fields, "direct")
		case p.Relay != "":
			fields = append(fields, "relayed via DERP "+p.Relay)
		}
		if targetsErr == nil {
			if wakeable[peerMatchKey(p.ID)] || wakeable[peerMatchKey(p.DNSName)] {
				fields = append(fields, "wakeable")
			} else {
				fields = append(fields, "not wakeable")
			}
		}
		fmt.Fprintf(stdout, "Peer: %s (%s)\n", firstNonEmpty(p.MachineName, p.HostName, p.DisplayName, p.ID), strings.Join(fields, ", "))
	}
	return 0
}

func peerMatchKey(v string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(v), "."))
}

func cliWake(addr string, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(stderr, "Error: wake requires a peer name or MAC address.")
		return 2
	}
	target := args[0]

	flags := flag.NewFlagSet("wake", flag.ContinueOnError)
	flags.SetOutput(stderr)
	broadcastFlag := flags.String("broadcast", "", "Broadcast address")
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, "Error: unexpected wake arguments.")
		return 2
	}
	broadcast := *broadcastFlag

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

func cliUpdate(addr string, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("update", flag.ContinueOnError)
	flags.SetOutput(stderr)
	apply := flags.Bool("apply", false, "Install the reviewed update and restart")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, "Error: unexpected update arguments.")
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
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
	if *apply {
		var result updateApplyDoc
		if err := postJSON(ctx, addr, "/api/system/update/apply", map[string]string{"expected_version": res.LatestVersion}, &result); err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "Installation: %s\nRestart required: %t\n", result.State, result.RestartRequired)
	}
	return 0
}

func cliSecureDesktop(addr string, args []string, stdout, stderr io.Writer) int {
	action := "status"
	if len(args) > 0 {
		action = args[0]
	}
	if len(args) > 1 || (action != "status" && action != "install" && action != "remove" && action != "settings") {
		fmt.Fprintln(stderr, "Error: secure-desktop expects status, install, remove, or settings.")
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var result secureDesktopDoc
	var err error
	if action == "status" {
		err = getJSON(ctx, addr, "/api/system/secure-desktop", &result)
	} else {
		err = postJSON(ctx, addr, "/api/system/secure-desktop", map[string]string{"action": action}, &result)
	}
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "Platform: %s\nSupported: %t\n", result.Platform, result.Supported)
	if result.Platform != "linux" {
		fmt.Fprintf(stdout, "Installed: %t\nApproval required: %t\n", result.Installed, result.ApprovalRequired)
	}
	fmt.Fprintf(stdout, "Ready: %t\nControl lease: %t\n", result.Ready, result.Active)
	if result.RemoteUnlockSupported {
		fmt.Fprintf(stdout, "Remote unlock: %t\nLocked control: %s\n", result.RemoteUnlockEnabled, result.LockedControl)
		if result.ConsoleSession != "" {
			fmt.Fprintf(stdout, "Console: %s\n", result.ConsoleSession)
		}
	}
	if result.Hint != "" {
		fmt.Fprintf(stdout, "Hint: %s\n", result.Hint)
	}
	return 0
}

func cliPrivacy(addr string, args []string, stdout, stderr io.Writer) int {
	action := "status"
	if len(args) > 0 {
		action = args[0]
	}
	if len(args) > 1 || (action != "status" && action != "on" && action != "off") {
		fmt.Fprintln(stderr, "Error: privacy expects status, on, or off.")
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	var result privacyDoc
	var err error
	switch action {
	case "status":
		err = getJSON(ctx, addr, "/api/system/privacy-screen", &result)
	case "on":
		err = postJSON(ctx, addr, "/api/system/privacy-screen", map[string]bool{"enabled": true}, &result)
	case "off":
		err = postJSON(ctx, addr, "/api/system/privacy-screen", map[string]bool{"enabled": false}, &result)
	}
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "Backend:   %s\nSupported: %t\nEnabled:   %t\n", result.Backend, result.Supported, result.Enabled)
	if result.Hint != "" {
		fmt.Fprintf(stdout, "Hint:      %s\n", result.Hint)
	}
	return 0
}

func cliDirectNetwork(addr string, args []string, stdout, stderr io.Writer) int {
	action := "status"
	if len(args) > 0 {
		action = args[0]
		args = args[1:]
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	var result directNetworkDoc
	var err error
	switch action {
	case "status":
		if len(args) != 0 {
			fmt.Fprintln(stderr, "Error: direct-network status takes no arguments.")
			return 2
		}
		err = getJSON(ctx, addr, "/api/network/direct", &result)
	case "on":
		if len(args) != 0 {
			fmt.Fprintln(stderr, "Error: direct-network on takes no arguments.")
			return 2
		}
		err = postJSON(ctx, addr, "/api/network/direct", map[string]any{"enabled": true}, &result)
	case "off":
		if len(args) != 0 {
			fmt.Fprintln(stderr, "Error: direct-network off takes no arguments.")
			return 2
		}
		err = postJSON(ctx, addr, "/api/network/direct", map[string]any{"enabled": false}, &result)
	case "rotate":
		if len(args) != 0 {
			fmt.Fprintln(stderr, "Error: direct-network rotate takes no arguments.")
			return 2
		}
		err = postJSON(ctx, addr, "/api/network/direct", map[string]any{"rotate_token": true}, &result)
	case "revoke-sessions":
		if len(args) != 0 {
			fmt.Fprintln(stderr, "Error: direct-network revoke-sessions takes no arguments.")
			return 2
		}
		err = postJSON(ctx, addr, "/api/network/direct", map[string]any{"revoke_sessions": true}, &result)
	case "clear-passphrase":
		if len(args) != 0 {
			fmt.Fprintln(stderr, "Error: direct-network clear-passphrase takes no arguments.")
			return 2
		}
		err = postJSON(ctx, addr, "/api/network/direct", map[string]any{"clear_passphrase": true}, &result)
	case "passphrase":
		if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
			fmt.Fprintln(stderr, "Error: direct-network passphrase requires a passphrase value.")
			return 2
		}
		err = postJSON(ctx, addr, "/api/network/direct", map[string]any{"passphrase": args[0]}, &result)
	case "revoke-on-disable":
		if len(args) != 1 || (args[0] != "on" && args[0] != "off") {
			fmt.Fprintln(stderr, "Error: direct-network revoke-on-disable expects on or off.")
			return 2
		}
		err = postJSON(ctx, addr, "/api/network/direct", map[string]any{"revoke_on_disable": args[0] == "on"}, &result)
	default:
		fmt.Fprintln(stderr, "Error: direct-network expects status, on, off, rotate, revoke-sessions, passphrase, clear-passphrase, or revoke-on-disable.")
		return 2
	}
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "Enabled:           %t\nPassphrase:        %t\nRevoke on disable: %t\n", result.Enabled, result.HasPassphrase, result.RevokeOnDisable)
	if result.Address != "" {
		fmt.Fprintf(stdout, "Address:           %s\n", result.Address)
	}
	if result.Fingerprint != "" {
		fmt.Fprintf(stdout, "Certificate:       %s\n", result.Fingerprint)
	}
	for _, u := range result.URLs {
		fmt.Fprintf(stdout, "URL:               %s\n", u)
	}
	return 0
}

func cliTailcat(addr string, args []string, stdout, stderr io.Writer) int {
	action := "status"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action = args[0]
		rest = args[1:]
	}

	flags := flag.NewFlagSet("tailcat", flag.ContinueOnError)
	flags.SetOutput(stderr)
	derpMap := flags.String("derp-map", "", "Custom DERP map HTTP(S) URL or local JSON file path")
	if err := flags.Parse(rest); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, "Error: unexpected tailcat arguments.")
		return 2
	}

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	var result struct {
		Enabled         bool   `json:"enabled"`
		Address         string `json:"address"`
		DERPMapURL      string `json:"derp_map_url"`
		DERPRegion      string `json:"derp_region"`
		RequireApproval bool   `json:"require_approval"`
		PersistKey      bool   `json:"persist_key"`
		ConnectedPeers  int    `json:"connected_peers"`
		TURNActive      bool   `json:"turn_active"`
		CLICommand      string `json:"cli_command"`
		Peers           []struct {
			NodeKey    string `json:"node_key"`
			Path       string `json:"path"`
			DirectAddr string `json:"direct_addr"`
			Relay      string `json:"relay"`
		} `json:"peers"`
	}

	var err error
	switch action {
	case "status":
		err = getJSON(ctx, addr, "/api/network/tailcat", &result)
	case "on":
		body := map[string]any{"enabled": true}
		if strings.TrimSpace(*derpMap) != "" {
			body["derp_map_url"] = strings.TrimSpace(*derpMap)
		}
		err = postJSON(ctx, addr, "/api/network/tailcat", body, &result)
	case "off":
		err = postJSON(ctx, addr, "/api/network/tailcat", map[string]any{"enabled": false}, &result)
	case "rotate":
		err = postJSON(ctx, addr, "/api/network/tailcat", map[string]any{"rotate_address": true}, &result)
	case "approval":
		err = postJSON(ctx, addr, "/api/network/tailcat", map[string]any{"require_approval": true}, &result)
	case "unattended":
		err = postJSON(ctx, addr, "/api/network/tailcat", map[string]any{"require_approval": false, "persist_key": true}, &result)
	default:
		fmt.Fprintln(stderr, "Error: usage: tailassist-agent tailcat [status|on|off|rotate|approval|unattended] [--derp-map <url|file>]")
		return 2
	}
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}

	accessMode := "approval-required (guest safe)"
	if !result.RequireApproval {
		accessMode = "unattended (self-machine)"
	}
	fmt.Fprintf(stdout, "Enabled:   %t\n", result.Enabled)
	fmt.Fprintf(stdout, "Access:    %s\n", accessMode)
	fmt.Fprintf(stdout, "Persist:   %t\n", result.PersistKey)
	if result.Address != "" {
		fmt.Fprintf(stdout, "Address:   %s\n", result.Address)
	}
	if result.DERPRegion != "" {
		fmt.Fprintf(stdout, "Region:    %s\n", result.DERPRegion)
	}
	if result.DERPMapURL != "" {
		fmt.Fprintf(stdout, "DERP map:  %s\n", result.DERPMapURL)
	}
	fmt.Fprintf(stdout, "TURN:      %t\n", result.TURNActive)
	fmt.Fprintf(stdout, "Peers:     %d\n", result.ConnectedPeers)
	for _, p := range result.Peers {
		detail := p.Path
		if p.DirectAddr != "" {
			detail += " " + p.DirectAddr
		} else if p.Relay != "" {
			detail += " (" + p.Relay + ")"
		}
		fmt.Fprintf(stdout, "  - %s: %s\n", p.NodeKey, detail)
	}
	if result.CLICommand != "" {
		fmt.Fprintf(stdout, "Connect:   %s\n", result.CLICommand)
	}
	return 0
}

func cliDisplay(addr string, args []string, stdout, stderr io.Writer) int {
	action := "list"
	if len(args) > 0 {
		action = args[0]
		args = args[1:]
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	switch action {
	case "install-driver":
		if len(args) != 0 {
			fmt.Fprintln(stderr, "Error: display install-driver takes no arguments.")
			return 2
		}
		installCtx, installCancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer installCancel()
		if err := postJSON(installCtx, addr, "/api/displays/driver/install", map[string]bool{"approve": true}, nil); err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, "Status: driver setup completed; inspect display list for availability.")
		return 0
	case "list":
		if len(args) != 0 {
			fmt.Fprintln(stderr, "Error: display list takes no arguments.")
			return 2
		}
		status, err := fetchJSON[display.Status](ctx, addr, "/api/displays/manage")
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "Backend: %s\nVirtual display creation: %t\nMode changes: %t\nDisplays: %d\n", status.Backend, status.CanCreate, status.CanSetMode, len(status.Displays))
		for _, d := range status.Displays {
			printDisplay(stdout, d)
			for _, m := range d.Modes {
				fmt.Fprintf(stdout, "  Mode: %s\n", formatCLIMode(m))
			}
		}
		if status.Hint != "" {
			fmt.Fprintf(stdout, "Hint: %s\n", status.Hint)
		}
		return 0
	case "remove":
		if len(args) != 1 || strings.TrimSpace(args[0]) == "" || strings.HasPrefix(args[0], "-") {
			fmt.Fprintln(stderr, "Error: display remove requires exactly one display ID.")
			return 2
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodDelete, baseURL(addr)+"/api/displays/virtual/"+url.PathEscape(args[0]), nil)
		if err == nil {
			err = doJSON(req, nil)
		}
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "Removed: %s\n", args[0])
		return 0
	case "add", "mode":
		id := ""
		if action == "mode" {
			if len(args) == 0 || strings.HasPrefix(args[0], "-") {
				fmt.Fprintln(stderr, "Error: display mode requires a display ID before its flags.")
				return 2
			}
			id = args[0]
			args = args[1:]
		}
		flags := flag.NewFlagSet("display "+action, flag.ContinueOnError)
		flags.SetOutput(stderr)
		width := flags.Int("width", 0, "Logical display width")
		height := flags.Int("height", 0, "Logical display height")
		hidpi := flags.Bool("hidpi", false, "Use 2x backing resolution (macOS)")
		hz := flags.Float64("hz", 60, "Refresh rate")
		if err := flags.Parse(args); err != nil {
			return 2
		}
		if flags.NArg() != 0 {
			fmt.Fprintln(stderr, "Error: unexpected display arguments.")
			return 2
		}
		scale := 1.0
		if *hidpi {
			scale = 2
		}
		mode := display.Mode{Width: *width, Height: *height, Scale: scale, RefreshHz: *hz}
		if err := mode.Validate(); err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 2
		}
		if action == "add" {
			var created display.Display
			if err := postJSON(ctx, addr, "/api/displays/virtual", mode, &created); err != nil {
				fmt.Fprintf(stderr, "Error: %v\n", err)
				return 1
			}
			printDisplay(stdout, created)
			return 0
		}
		if err := postJSON(ctx, addr, "/api/displays/"+url.PathEscape(id)+"/mode", mode, nil); err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "Display: %s\nMode: %s\nStatus: applied\n", id, formatCLIMode(mode))
		return 0
	default:
		fmt.Fprintln(stderr, "Error: display expects list, add, remove, mode, or install-driver.")
		return 2
	}
}
func formatCLIMode(m display.Mode) string {
	return fmt.Sprintf("%dx%d @ %.2f Hz, %.0fx", m.Width, m.Height, m.RefreshHz, m.Scale)
}
func printDisplay(out io.Writer, d display.Display) {
	fmt.Fprintf(out, "Display: %s (%s)\nVirtual: %t\nCurrent mode: %s\n", d.ID, d.Name, d.Virtual, formatCLIMode(d.Current))
	if d.State == display.StateActiveWhenShared {
		fmt.Fprintln(out, "State: starts when shared")
	}
}

func enrichHealthTransport(ctx context.Context, addr string, h *healthDoc) {
	status, err := fetchJSON[protocol.TailnetStatusResponse](ctx, addr, "/api/tailnet/status")
	if err != nil {
		// Older agents may include HTTPS=true in health. Otherwise the transport
		// is unknown: do not invent a cleartext URL after a failed status request.
		h.TransportKnown = h.Capabilities.HTTPSEnabled
		return
	}
	h.TransportKnown = true
	h.Capabilities.HTTPSEnabled = status.Capabilities.HTTPSEnabled
	h.ListenAddr = status.ListenAddr
	if status.MagicDNSName != "" {
		h.MagicDNSName = status.MagicDNSName
	}
}
func printStatusDetails(ctx context.Context, addr string, out io.Writer) {
	var capture protocol.CaptureStatusResponse
	var peers protocol.TailnetPeersResponse
	var rooms protocol.ListRoomsResponse
	var captureErr, peersErr, roomsErr error
	var wg sync.WaitGroup
	wg.Add(3)
	go func() { defer wg.Done(); captureErr = getJSON(ctx, addr, "/api/capture/status", &capture) }()
	go func() { defer wg.Done(); peersErr = getJSON(ctx, addr, "/api/tailnet/peers", &peers) }()
	go func() { defer wg.Done(); roomsErr = getJSON(ctx, addr, "/api/rooms", &rooms) }()
	wg.Wait()
	if captureErr == nil {
		fmt.Fprintf(out, "Displays: %d\n", len(capture.Displays))
		for _, d := range capture.Displays {
			fmt.Fprintf(out, "  Display: %s (%s), %dx%d, %.1fx\n", d.ID, d.Name, d.Width, d.Height, d.Scale)
		}
		state := "stopped"
		if capture.Streaming {
			state = "streaming"
		}
		fmt.Fprintf(out, "Capture: %s, %s, display %s, %d frames\n", state, firstNonEmpty(capture.ActiveCodec, "unknown codec"), firstNonEmpty(capture.ActiveDisplayID, "none"), capture.FramesSent)
	}
	if peersErr == nil {
		fmt.Fprintf(out, "Tailnet peers: %d\n", len(peers.Peers))
		for _, p := range peers.Peers {
			state := "offline"
			if p.Online {
				state = "online"
			}
			path := "path unknown"
			if p.Relay != "" {
				path = "DERP " + p.Relay
			} else if p.DirectAddr != "" {
				path = "direct"
			}
			fmt.Fprintf(out, "  Peer: %s (%s, %s)\n", firstNonEmpty(p.MachineName, p.HostName, p.ID), state, path)
		}
	}
	if roomsErr == nil {
		active := 0
		for _, r := range rooms.Rooms {
			if !r.Closed {
				active++
			}
		}
		fmt.Fprintf(out, "Sessions: %d open rooms\n", active)
		for _, r := range rooms.Rooms {
			if r.Closed {
				continue
			}
			fmt.Fprintf(out, "  Session: %s, %d approved, %d pending\n", r.ID, r.ApprovedCount, r.PendingCount)
		}
	}
}

// --- wire shapes (kept local so the CLI never imports the server packages) ---

type healthDoc struct {
	Status         string   `json:"status"`
	Version        string   `json:"version"`
	Mode           string   `json:"mode"`
	Hostname       string   `json:"hostname"`
	MachineName    string   `json:"machine_name"`
	HostOS         string   `json:"host_os"`
	InputReady     bool     `json:"input_ready"`
	InputHint      string   `json:"input_hint"`
	CaptureReady   *bool    `json:"capture_ready"`
	AudioReady     *bool    `json:"audio_ready"`
	CaptureHint    string   `json:"capture_hint"`
	TailnetReady   bool     `json:"tailnet_ready"`
	FunnelActive   bool     `json:"funnel_active"`
	FunnelURL      string   `json:"funnel_url"`
	MagicDNSName   string   `json:"magic_dns_name"`
	TailnetIPs     []string `json:"tailnet_ips"`
	AuthURL        string   `json:"auth_url"`
	ActiveRooms    int      `json:"active_rooms"`
	UptimeSec      int64    `json:"uptime_sec"`
	ListenAddr     string   `json:"-"`
	TransportKnown bool     `json:"-"`
	Capabilities   struct {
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
		DNS       string `json:"dns"`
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

type updateApplyDoc struct {
	State           string `json:"state"`
	RestartRequired bool   `json:"restart_required"`
}
type secureDesktopDoc struct {
	RemoteUnlockSupported bool   `json:"remote_unlock_supported"`
	RemoteUnlockEnabled   bool   `json:"remote_unlock_enabled"`
	LockedControl         string `json:"locked_control"`
	ConsoleSession        string `json:"console_session"`
	Platform              string `json:"platform"`
	Supported             bool   `json:"supported"`
	Installed             bool   `json:"installed"`
	Ready                 bool   `json:"ready"`
	Active                bool   `json:"active"`
	ApprovalRequired      bool   `json:"approval_required"`
	Hint                  string `json:"hint"`
}

type privacyDoc struct {
	Supported bool   `json:"supported"`
	Enabled   bool   `json:"enabled"`
	Backend   string `json:"backend"`
	Hint      string `json:"hint"`
}

type directNetworkDoc struct {
	Enabled         bool     `json:"enabled"`
	Address         string   `json:"address"`
	URLs            []string `json:"urls"`
	Fingerprint     string   `json:"certificate_sha256"`
	HasPassphrase   bool     `json:"has_passphrase"`
	RevokeOnDisable bool     `json:"revoke_on_disable"`
}

// --- helpers ---

func hostURL(h healthDoc) string {
	if h.MagicDNSName == "" || !h.TransportKnown {
		return ""
	}
	scheme := "http"
	if h.Capabilities.HTTPSEnabled {
		scheme = "https"
	}
	host := strings.TrimSuffix(h.MagicDNSName, ".")
	if _, port, err := net.SplitHostPort(h.ListenAddr); err == nil && port != "" && !((scheme == "https" && port == "443") || (scheme == "http" && port == "80")) {
		host = net.JoinHostPort(host, port)
	}
	return fmt.Sprintf("%s://%s", scheme, host)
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
	if h.MagicDNSName != "" && !h.Capabilities.HTTPSEnabled && h.Mode != "dev-local" {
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
	addr = strings.TrimSpace(addr)
	if strings.HasPrefix(addr, "http://") || strings.HasPrefix(addr, "https://") {
		return strings.TrimSuffix(addr, "/")
	}
	if host, port, err := net.SplitHostPort(addr); err == nil && port != "" {
		if host == "" || host == "0.0.0.0" || host == "::" {
			return "http://" + net.JoinHostPort("127.0.0.1", port)
		}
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
