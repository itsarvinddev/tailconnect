// Package tailnet defines the embedded Tailscale (tsnet) transport interface,
// WhoIs identity model, ListenTLS / ListenFunnel configuration, Tailscale REST
// API v2 device-invites client interface, and a working LocalDev transport for
// zero-setup --dev-local development.
//
// Milestone 1 integrates tailscale.com/tsnet as the production implementation
// of Node, including direct Tailscale IP dialing and the optional 127.0.0.1
// loopback proxy to bypass broken OS DNS resolvers such as NextDNS.
package tailnet

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"
)

// ErrFunnelUnsupported is returned by transports that cannot expose public Funnel listeners.
var ErrFunnelUnsupported = errors.New("tailscale funnel is not available in local-dev transport")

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
}

// LoopbackProxyConfig configures a local 127.0.0.1 proxy tunneling requests over
// tsnet.Dial to bypass broken OS DNS resolvers (e.g. NextDNS split-DNS drops).
type LoopbackProxyConfig struct {
	Enabled    bool
	ListenAddr string
}

// NodeStatus reports live connectivity state of the embedded node.
type NodeStatus struct {
	Mode         string   `json:"mode"`
	Hostname     string   `json:"hostname"`
	Ready        bool     `json:"ready"`
	FunnelActive bool     `json:"funnel_active"`
	ListenAddr   string   `json:"listen_addr,omitempty"`
	TailnetIPs   []string `json:"tailnet_ips,omitempty"`
	MagicDNSName string   `json:"magic_dns_name,omitempty"`
}

// Node abstracts embedded Tailscale (tailscale.com/tsnet) networking so the
// signaling, WebRTC, and file transfer subsystems remain cleanly testable.
type Node interface {
	Start(ctx context.Context) error
	Close() error
	ListenTLS(cfg TLSConfig) (net.Listener, error)
	ListenFunnel(cfg FunnelConfig) (net.Listener, error)
	DialContext(ctx context.Context, network, addr string) (net.Conn, error)
	WhoIs(ctx context.Context, remoteAddr string) (WhoIsIdentity, error)
	Status() NodeStatus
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

// DialContext dials using the standard net.Dialer in local-dev mode.
func (n *LocalDevNode) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, network, addr)
}

// WhoIs synthesizes a verified local developer identity for loopback peers.
func (n *LocalDevNode) WhoIs(_ context.Context, remoteAddr string) (WhoIsIdentity, error) {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	return WhoIsIdentity{
		NodeStableID: "local-dev-node",
		NodeName:     n.hostname,
		LoginName:    "dev@local.tailassist",
		DisplayName:  "Local Dev User",
		TailnetIPs:   []string{host},
	}, nil
}

// Status returns the current state of the LocalDevNode.
func (n *LocalDevNode) Status() NodeStatus {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return NodeStatus{
		Mode:         "dev-local",
		Hostname:     n.hostname,
		Ready:        n.started,
		FunnelActive: false,
		ListenAddr:   n.addr,
		TailnetIPs:   []string{"127.0.0.1"},
		MagicDNSName: n.hostname + ".local",
	}
}
