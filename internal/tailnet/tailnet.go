// Package tailnet implements the embedded Tailscale (tailscale.com/tsnet)
// transport, WhoIs identity resolution, ListenTLS / on-demand ListenFunnel
// management, capability checks (MagicDNS/HTTPS/Funnel), peer discovery,
// direct-IP DNS-bypass dialing + 127.0.0.1 loopback proxy, Tailscale REST API
// v2 device-invites, and a zero-setup LocalDevNode for --dev-local mode.
package tailnet

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"
)

var (
	// ErrFunnelUnsupported is returned by transports that cannot expose public Funnel listeners.
	ErrFunnelUnsupported = errors.New("tailscale funnel is not available in local-dev transport")
	// ErrNodeNotReady is returned when an operation requires a Running tailnet node.
	ErrNodeNotReady = errors.New("tailnet node is not ready")
	// ErrLoginNotRequired is returned by transports that do not require Tailscale SSO login.
	ErrLoginNotRequired = errors.New("interactive login is not required in local-dev mode")
)

// DefaultFunnelAddr uses port 8443 (one of Tailscale Funnel's supported ports:
// 443, 8443, 10000) with tsnet.FunnelOnly() so on-demand Guest Funnel never
// collides with the Private Tailnet ListenTLS listener on :443.
const DefaultFunnelAddr = ":8443"

// DefaultFunnelTURNAddr uses Tailscale Funnel's port 10000 for the embedded
// self-hosted TURN-over-TLS relay (`turns:<magicDNS>:10000?transport=tcp`),
// allowing WebRTC voice, camera, and screen-share to traverse double Symmetric
// NAT / CGNAT with zero third-party TURN servers.
const (
	DefaultFunnelTURNPort = 10000
	DefaultFunnelTURNAddr = ":10000"
)

// WhoIsIdentity captures verified Tailscale peer identity resolved via LocalClient.WhoIs.
type WhoIsIdentity struct {
	NodeStableID string   `json:"node_stable_id"`
	NodeName     string   `json:"node_name"`
	LoginName    string   `json:"login_name"`
	DisplayName  string   `json:"display_name"`
	TailnetIPs   []string `json:"tailnet_ips,omitempty"`
	Tags         []string `json:"tags,omitempty"`
	IsTagged     bool     `json:"is_tagged"`
}

// Capabilities reports tailnet feature readiness needed by Private Tailnet and Guest Funnel modes.
type Capabilities struct {
	MagicDNSEnabled bool     `json:"magic_dns_enabled"`
	HTTPSEnabled    bool     `json:"https_enabled"`
	FunnelCapable   bool     `json:"funnel_capable"`
	CertDomains     []string `json:"cert_domains,omitempty"`
	Warnings        []string `json:"warnings,omitempty"`
}

// PeerInfo summarizes a peer discovered on the current tailnet.
type PeerInfo struct {
	ID          string    `json:"id"`
	HostName    string    `json:"hostname"`
	DNSName     string    `json:"dns_name,omitempty"`
	OS          string    `json:"os,omitempty"`
	LoginName   string    `json:"login_name,omitempty"`
	DisplayName string    `json:"display_name,omitempty"`
	TailnetIPs  []string  `json:"tailnet_ips,omitempty"`
	Tags        []string  `json:"tags,omitempty"`
	Online      bool      `json:"online"`
	Active      bool      `json:"active"`
	DirectAddr  string    `json:"direct_addr,omitempty"`
	Relay       string    `json:"relay,omitempty"`
	LastSeen    time.Time `json:"last_seen,omitempty"`
}

// TLSConfig configures tsnet.Server.ListenTLS for Private Tailnet mode.
type TLSConfig struct {
	Addr          string
	MagicDNSFQDN  string
	AllowDirectIP bool
}

// FunnelConfig configures on-demand tsnet.Server.ListenFunnel for Guest Browser Meet/Support.
type FunnelConfig struct {
	Addr        string
	MaxDuration time.Duration
	FunnelOnly  bool
}

// LoopbackProxyConfig configures a local 127.0.0.1 proxy tunneling requests over
// tsnet.Dial to bypass broken OS DNS resolvers (e.g. NextDNS split-DNS drops).
type LoopbackProxyConfig struct {
	Enabled    bool
	ListenAddr string
}

// NodeStatus reports live connectivity state of the embedded node.
type NodeStatus struct {
	Mode              string       `json:"mode"`
	Hostname          string       `json:"hostname"`
	BackendState      string       `json:"backend_state"`
	Ready             bool         `json:"ready"`
	AuthURL           string       `json:"auth_url,omitempty"`
	TailnetName       string       `json:"tailnet_name,omitempty"`
	SelfLogin         string       `json:"self_login,omitempty"`
	SelfDisplayName   string       `json:"self_display_name,omitempty"`
	SelfDeviceID      string       `json:"self_device_id,omitempty"`
	FunnelActive      bool         `json:"funnel_active"`
	FunnelURL         string       `json:"funnel_url,omitempty"`
	ListenAddr        string       `json:"listen_addr,omitempty"`
	LoopbackProxyAddr string       `json:"loopback_proxy_addr,omitempty"`
	TailnetIPs        []string     `json:"tailnet_ips,omitempty"`
	MagicDNSName      string       `json:"magic_dns_name,omitempty"`
	Capabilities      Capabilities `json:"capabilities"`
	PeerCount         int          `json:"peer_count"`
	OnlinePeerCount   int          `json:"online_peer_count"`
}

// Node abstracts embedded Tailscale (tailscale.com/tsnet) networking so the
// signaling, WebRTC, and file transfer subsystems remain cleanly testable.
type Node interface {
	Start(ctx context.Context) error
	Close() error
	ListenTLS(cfg TLSConfig) (net.Listener, error)
	ListenFunnel(cfg FunnelConfig) (net.Listener, error)
	StopFunnel() error
	DialContext(ctx context.Context, network, addr string) (net.Conn, error)
	WhoIs(ctx context.Context, remoteAddr string) (WhoIsIdentity, error)
	Peers(ctx context.Context) ([]PeerInfo, error)
	StartLogin(ctx context.Context) (string, error)
	Status() NodeStatus
}

// ExtraFunnelNode is optionally implemented by tailnet nodes that support
// opening secondary Tailscale Funnel ports (e.g. :10000 for embedded TURN-over-TLS)
// alongside the primary HTTPS guest signaling port (:8443).
type ExtraFunnelNode interface {
	ListenFunnelExtra(cfg FunnelConfig) (net.Listener, error)
}

// DeviceInviteRequest models Tailscale REST API v2 POST /api/v2/device/{deviceId}/device-invites.
type DeviceInviteRequest struct {
	DeviceID         string `json:"device_id"`
	MultiUse         bool   `json:"multi_use"`
	AllowExitNode    bool   `json:"allow_exit_node"`
	Email            string `json:"email,omitempty"`
	TailnetDisplayID string `json:"tailnet_display_id,omitempty"`
}

// DeviceInviteResponse represents a generated cross-tailnet share invite.
type DeviceInviteResponse struct {
	ID        string    `json:"id"`
	InviteURL string    `json:"invite_url"`
	CreatedAt time.Time `json:"created_at"`
	Accepted  bool      `json:"accepted"`
}

// DeviceInviteClient defines one-click cross-tailnet sharing via Tailscale REST API v2.
type DeviceInviteClient interface {
	CreateInvite(ctx context.Context, req DeviceInviteRequest) (DeviceInviteResponse, error)
	ListInvites(ctx context.Context, deviceID string) ([]DeviceInviteResponse, error)
	DeleteInvite(ctx context.Context, inviteID string) error
}

// LocalDevNode is a working Node implementation backed by standard TCP loopback
// listeners, used when running with --dev-local.
type LocalDevNode struct {
	mu       sync.RWMutex
	hostname string
	addr     string
	started  bool
	listener net.Listener
}

// NewLocalDevNode creates a local development transport bound to addr.
func NewLocalDevNode(hostname, addr string) *LocalDevNode {
	if hostname == "" {
		hostname = "tailassist-local"
	}
	if addr == "" {
		addr = "127.0.0.1:7443"
	}
	return &LocalDevNode{
		hostname: hostname,
		addr:     addr,
	}
}

// Start marks the local node ready.
func (n *LocalDevNode) Start(_ context.Context) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.started = true
	return nil
}

// Close stops any active listener.
func (n *LocalDevNode) Close() error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.started = false
	if n.listener != nil {
		err := n.listener.Close()
		n.listener = nil
		return err
	}
	return nil
}

// ListenTLS opens a local TCP listener (plaintext HTTP in dev-local mode).
func (n *LocalDevNode) ListenTLS(cfg TLSConfig) (net.Listener, error) {
	n.mu.Lock()
	defer n.mu.Unlock()

	addr := cfg.Addr
	if addr == "" {
		addr = n.addr
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("local-dev listen %s: %w", addr, err)
	}
	n.listener = ln
	n.addr = ln.Addr().String()
	n.started = true
	return ln, nil
}

// ListenFunnel is unsupported in LocalDevNode; Funnel requires embedded tsnet.
func (n *LocalDevNode) ListenFunnel(_ FunnelConfig) (net.Listener, error) {
	return nil, ErrFunnelUnsupported
}

// StopFunnel is a no-op in LocalDevNode.
func (n *LocalDevNode) StopFunnel() error {
	return nil
}

// DialContext dials using the standard net.Dialer in local-dev mode.
func (n *LocalDevNode) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, network, addr)
}

// WhoIs synthesizes a verified local developer identity for loopback peers.
// Non-loopback addresses are rejected so a LAN/external caller cannot spoof
// host identity when --dev-local is bound to a non-loopback address.
func (n *LocalDevNode) WhoIs(_ context.Context, remoteAddr string) (WhoIsIdentity, error) {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip := net.ParseIP(strings.TrimSpace(host))
	if ip == nil || !ip.IsLoopback() {
		return WhoIsIdentity{}, fmt.Errorf("local-dev whois: %q is not a loopback peer", host)
	}
	return WhoIsIdentity{
		NodeStableID: "local-dev-node",
		NodeName:     n.hostname,
		LoginName:    "dev@local.tailassist",
		DisplayName:  "Local Dev User",
		TailnetIPs:   []string{host},
	}, nil
}

// Peers returns an empty peer list in offline dev-local mode.
func (n *LocalDevNode) Peers(_ context.Context) ([]PeerInfo, error) {
	return []PeerInfo{}, nil
}

// StartLogin reports that interactive Tailscale SSO is not required in dev-local mode.
func (n *LocalDevNode) StartLogin(_ context.Context) (string, error) {
	return "", ErrLoginNotRequired
}

// Status returns the current state of the LocalDevNode.
func (n *LocalDevNode) Status() NodeStatus {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return NodeStatus{
		Mode:            "dev-local",
		Hostname:        n.hostname,
		BackendState:    "LocalDev",
		Ready:           n.started,
		TailnetName:     "local.dev",
		SelfLogin:       "dev@local.tailassist",
		SelfDisplayName: "Local Dev User",
		SelfDeviceID:    "local-dev-node",
		FunnelActive:    false,
		ListenAddr:      n.addr,
		TailnetIPs:      []string{"127.0.0.1"},
		MagicDNSName:    n.hostname + ".local",
		Capabilities: Capabilities{
			MagicDNSEnabled: false,
			HTTPSEnabled:    false,
			FunnelCapable:   false,
			Warnings: []string{
				"Running in --dev-local offline mode; start without --dev-local (TAILASSIST_MODE=tailnet) to use embedded Tailscale (tsnet).",
			},
		},
	}
}
