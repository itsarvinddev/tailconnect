package protocol

import "time"

// TailnetCapabilities reports MagicDNS, HTTPS, and Funnel readiness on the host's tailnet.
type TailnetCapabilities struct {
	MagicDNSEnabled bool     `json:"magic_dns_enabled"`
	HTTPSEnabled    bool     `json:"https_enabled"`
	FunnelCapable   bool     `json:"funnel_capable"`
	CertDomains     []string `json:"cert_domains,omitempty"`
	Warnings        []string `json:"warnings,omitempty"`
}

// TailnetStatusResponse is returned by GET /api/tailnet/status.
type TailnetStatusResponse struct {
	Mode              string              `json:"mode"`
	Hostname          string              `json:"hostname"`
	BackendState      string              `json:"backend_state"`
	Ready             bool                `json:"ready"`
	AuthURL           string              `json:"auth_url,omitempty"`
	TailnetName       string              `json:"tailnet_name,omitempty"`
	SelfLogin         string              `json:"self_login,omitempty"`
	SelfDisplayName   string              `json:"self_display_name,omitempty"`
	FunnelActive      bool                `json:"funnel_active"`
	FunnelURL         string              `json:"funnel_url,omitempty"`
	ListenAddr        string              `json:"listen_addr,omitempty"`
	LoopbackProxyAddr string              `json:"loopback_proxy_addr,omitempty"`
	TailnetIPs        []string            `json:"tailnet_ips,omitempty"`
	MagicDNSName      string              `json:"magic_dns_name,omitempty"`
	Capabilities      TailnetCapabilities `json:"capabilities"`
	PeerCount         int                 `json:"peer_count"`
	OnlinePeerCount   int                 `json:"online_peer_count"`
}

// TailnetPeer represents a discovered peer on the user's tailnet.
type TailnetPeer struct {
	ID               string    `json:"id"`
	HostName         string    `json:"hostname"`
	MachineName      string    `json:"machine_name,omitempty"`
	DNSName          string    `json:"dns_name,omitempty"`
	OS               string    `json:"os,omitempty"`
	LoginName        string    `json:"login_name,omitempty"`
	DisplayName      string    `json:"display_name,omitempty"`
	TailnetIPs       []string  `json:"tailnet_ips,omitempty"`
	Tags             []string  `json:"tags,omitempty"`
	Online           bool      `json:"online"`
	Active           bool      `json:"active"`
	IsCurrentMachine bool      `json:"is_current_machine,omitempty"`
	IsTailAssist     bool      `json:"is_tailassist,omitempty"`
	CanRemoteControl bool      `json:"can_remote_control,omitempty"`
	DirectAddr       string    `json:"direct_addr,omitempty"`
	Relay            string    `json:"relay,omitempty"`
	LastSeen         time.Time `json:"last_seen,omitempty"`
}

// TailnetPeersResponse is returned by GET /api/tailnet/peers.
type TailnetPeersResponse struct {
	Peers []TailnetPeer `json:"peers"`
}

// TailnetLoginResponse is returned by POST /api/tailnet/login.
type TailnetLoginResponse struct {
	AuthURL      string `json:"auth_url,omitempty"`
	BackendState string `json:"backend_state"`
	Ready        bool   `json:"ready"`
}

// TailnetFunnelRequest is sent to POST /api/tailnet/funnel.
type TailnetFunnelRequest struct {
	Enabled bool   `json:"enabled"`
	RoomID  string `json:"room_id,omitempty"`
}

// CreateDeviceInviteRequest is sent to POST /api/tailnet/invites.
type CreateDeviceInviteRequest struct {
	MultiUse      bool   `json:"multi_use,omitempty"`
	AllowExitNode bool   `json:"allow_exit_node,omitempty"`
	Email         string `json:"email,omitempty"`
}

// DeviceInvite mirrors a Tailscale device-invite on the wire.
type DeviceInvite struct {
	ID        string    `json:"id"`
	InviteURL string    `json:"invite_url"`
	CreatedAt time.Time `json:"created_at"`
	Accepted  bool      `json:"accepted"`
}

// DeviceInvitesResponse is returned by GET /api/tailnet/invites.
type DeviceInvitesResponse struct {
	DeviceID string         `json:"device_id,omitempty"`
	Invites  []DeviceInvite `json:"invites"`
}
