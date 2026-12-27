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
	ErrFunnelUnsupported = errors.New("tailscale funnel is not available in local-dev transport")
	ErrNodeNotReady      = errors.New("tailnet node is not ready")
	ErrLoginNotRequired  = errors.New("interactive login is not required in local-dev mode")
)

// Tailscale Funnel only permits ports 443 (used by ListenTLS), 8443, and 10000.
const (
	DefaultFunnelAddr     = ":8443"
	DefaultFunnelTURNPort = 10000
	DefaultFunnelTURNAddr = ":10000"
)

type WhoIsIdentity struct {
	NodeStableID string   `json:"node_stable_id"`
	NodeName     string   `json:"node_name"`
	LoginName    string   `json:"login_name"`
	DisplayName  string   `json:"display_name"`
	TailnetIPs   []string `json:"tailnet_ips,omitempty"`
	Tags         []string `json:"tags,omitempty"`
	IsTagged     bool     `json:"is_tagged"`
}

type Capabilities struct {
	MagicDNSEnabled bool     `json:"magic_dns_enabled"`
	HTTPSEnabled    bool     `json:"https_enabled"`
	FunnelCapable   bool     `json:"funnel_capable"`
	CertDomains     []string `json:"cert_domains,omitempty"`
	Warnings        []string `json:"warnings,omitempty"`
}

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

type TLSConfig struct {
	Addr          string
	MagicDNSFQDN  string
	AllowDirectIP bool
}

type FunnelConfig struct {
	Addr        string
	MaxDuration time.Duration
	FunnelOnly  bool
}

type LoopbackProxyConfig struct {
	Enabled    bool
	ListenAddr string
}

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

type FunnelSetup struct {
	Ready bool
	URL   string
}

type FunnelSetupNode interface {
	FunnelSetup(ctx context.Context) (FunnelSetup, error)
}

// Media travels over UDP, which the built-in node can only carry through sockets it opens itself.
type PacketListener interface {
	ListenPacket() (net.PacketConn, error)
}

type ExtraFunnelNode interface {
	ListenFunnelExtra(cfg FunnelConfig) (net.Listener, error)
}

type DeviceInviteRequest struct {
	DeviceID         string `json:"device_id"`
	MultiUse         bool   `json:"multi_use"`
	AllowExitNode    bool   `json:"allow_exit_node"`
	Email            string `json:"email,omitempty"`
	TailnetDisplayID string `json:"tailnet_display_id,omitempty"`
}

type DeviceInviteResponse struct {
	ID        string    `json:"id"`
	InviteURL string    `json:"invite_url"`
	CreatedAt time.Time `json:"created_at"`
	Accepted  bool      `json:"accepted"`
}

type DeviceInviteClient interface {
	CreateInvite(ctx context.Context, req DeviceInviteRequest) (DeviceInviteResponse, error)
	ListInvites(ctx context.Context, deviceID string) ([]DeviceInviteResponse, error)
	DeleteInvite(ctx context.Context, inviteID string) error
}

type LocalDevNode struct {
	mu       sync.RWMutex
	hostname string
	addr     string
	started  bool
	listener net.Listener
}

func NewLocalDevNode(hostname, addr string) *LocalDevNode {
	if hostname == "" {
		hostname = "tailconnect-local"
	}
	if addr == "" {
		addr = "127.0.0.1:7443"
	}
	return &LocalDevNode{
		hostname: hostname,
		addr:     addr,
	}
}

func (n *LocalDevNode) Start(_ context.Context) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.started = true
	return nil
}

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

func (n *LocalDevNode) ListenFunnel(_ FunnelConfig) (net.Listener, error) {
	return nil, ErrFunnelUnsupported
}

func (n *LocalDevNode) StopFunnel() error {
	return nil
}

func (n *LocalDevNode) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, network, addr)
}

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
		LoginName:    "dev@local.tailconnect",
		DisplayName:  "Local Dev User",
		TailnetIPs:   []string{host},
	}, nil
}

func (n *LocalDevNode) Peers(_ context.Context) ([]PeerInfo, error) {
	return []PeerInfo{}, nil
}

func (n *LocalDevNode) StartLogin(_ context.Context) (string, error) {
	return "", ErrLoginNotRequired
}

func (n *LocalDevNode) Status() NodeStatus {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return NodeStatus{
		Mode:            "dev-local",
		Hostname:        n.hostname,
		BackendState:    "LocalDev",
		Ready:           n.started,
		TailnetName:     "local.dev",
		SelfLogin:       "dev@local.tailconnect",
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
				"Running in --dev-local offline mode; start without --dev-local (TAILCONNECT_MODE=tailnet) to use embedded Tailscale (tsnet).",
			},
		},
	}
}
