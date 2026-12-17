package wol

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	defaultRelayTimeout = 5 * time.Second
	maxRelayErrorBytes  = 4 << 10
)

type RelayPeer struct {
	ID      string
	Name    string
	URL     string
	Online  bool
	Subnets []string
}

type Relay struct {
	Peers   func(ctx context.Context) ([]RelayPeer, error)
	Client  *http.Client
	Timeout time.Duration
}

type relayRequest struct {
	MAC       string `json:"mac"`
	Broadcast string `json:"broadcast"`
}

func (r *Relay) Wake(ctx context.Context, mac net.HardwareAddr, broadcast net.IP, subnet string) (string, error) {
	if r == nil || r.Peers == nil {
		return "", fmt.Errorf("%w: no relay peers are configured", ErrUnreachable)
	}
	if broadcast == nil {
		return "", fmt.Errorf("%w: no broadcast address is known for %s", ErrUnreachable, subnet)
	}

	peers, err := r.Peers(ctx)
	if err != nil {
		return "", fmt.Errorf("%w: listing relay peers: %v", ErrUnreachable, err)
	}

	candidates := make([]RelayPeer, 0, len(peers))
	var considered []string
	for _, peer := range peers {
		if !peer.Online {
			continue
		}
		if !peerCovers(peer, subnet) {
			continue
		}
		considered = append(considered, peerLabel(peer))
		candidates = append(candidates, peer)
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("%w: no online peer is on subnet %s (checked peers: %s)",
			ErrUnreachable, subnet, describeList(peerNames(peers)))
	}

	var failures []string
	for _, peer := range candidates {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if err := r.post(ctx, peer, mac, broadcast); err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", peerLabel(peer), err))
			continue
		}
		return fmt.Sprintf("relay %s %s", peerLabel(peer), broadcast), nil
	}

	return "", fmt.Errorf("%w: every peer on subnet %s failed (%s)",
		ErrUnreachable, subnet, strings.Join(failures, "; "))
}

func (r *Relay) post(ctx context.Context, peer RelayPeer, mac net.HardwareAddr, broadcast net.IP) error {
	endpoint, peerOrigin, err := relayEndpoint(peer.URL)
	if err != nil {
		return err
	}

	body, err := json.Marshal(relayRequest{MAC: mac.String(), Broadcast: broadcast.String()})
	if err != nil {
		return err
	}

	timeout := r.Timeout
	if timeout <= 0 {
		timeout = defaultRelayTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", peerOrigin)

	client := r.Client
	if client == nil {
		client = &http.Client{Timeout: timeout}
	}

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxRelayErrorBytes))
		return nil
	}
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, maxRelayErrorBytes))
	return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
}

func relayEndpoint(raw string) (endpoint, peerOrigin string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", fmt.Errorf("relay peer has no URL")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", "", fmt.Errorf("invalid relay peer URL %q: %w", raw, err)
	}
	switch parsed.Scheme {
	case "http", "https":
	default:
		return "", "", fmt.Errorf("relay peer URL %q must use http or https", raw)
	}
	if parsed.Host == "" {
		return "", "", fmt.Errorf("relay peer URL %q has no host", raw)
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + "/api/wake"
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String(), strings.TrimRight(trimmed, "/"), nil
}

func peerCovers(peer RelayPeer, subnet string) bool {
	for _, candidate := range peer.Subnets {
		if SubnetsMatch(candidate, subnet) {
			return true
		}
	}
	return false
}

func peerLabel(peer RelayPeer) string {
	for _, candidate := range []string{peer.Name, peer.ID, peer.URL} {
		if trimmed := strings.TrimSpace(candidate); trimmed != "" {
			return trimmed
		}
	}
	return "unknown-peer"
}

func peerNames(peers []RelayPeer) []string {
	out := make([]string, 0, len(peers))
	for _, peer := range peers {
		if !peer.Online {
			continue
		}
		out = append(out, fmt.Sprintf("%s[%s]", peerLabel(peer), strings.Join(peer.Subnets, ",")))
	}
	return out
}

func describeList(items []string) string {
	if len(items) == 0 {
		return "none"
	}
	return strings.Join(items, ", ")
}
