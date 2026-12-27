package protocol

import "time"

type TailnetCapabilities struct {
	MagicDNSEnabled bool     `json:"magic_dns_enabled"`
	HTTPSEnabled    bool     `json:"https_enabled"`
	FunnelCapable   bool     `json:"funnel_capable"`
	CertDomains     []string `json:"cert_domains,omitempty"`
	Warnings        []string `json:"warnings,omitempty"`
}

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
	IsTailConnect     bool      `json:"is_tailassist,omitempty"`
	CanRemoteControl bool      `json:"can_remote_control,omitempty"`
	DirectAddr       string    `json:"direct_addr,omitempty"`
	Relay            string    `json:"relay,omitempty"`
	LastSeen         time.Time `json:"last_seen,omitempty"`
}

type TailnetPeersResponse struct {
	Peers []TailnetPeer `json:"peers"`
}

type TailnetLoginResponse struct {
	AuthURL      string `json:"auth_url,omitempty"`
	BackendState string `json:"backend_state"`
	Ready        bool   `json:"ready"`
}

type TailnetFunnelRequest struct {
	Enabled bool   `json:"enabled"`
	RoomID  string `json:"room_id,omitempty"`
}

type TailnetFunnelSetupResponse struct {
	Ready bool   `json:"ready"`
	URL   string `json:"url,omitempty"`
}

type CreateDeviceInviteRequest struct {
	MultiUse      bool   `json:"multi_use,omitempty"`
	AllowExitNode bool   `json:"allow_exit_node,omitempty"`
	Email         string `json:"email,omitempty"`
}

type DeviceInvite struct {
	ID        string    `json:"id"`
	InviteURL string    `json:"invite_url"`
	CreatedAt time.Time `json:"created_at"`
	Accepted  bool      `json:"accepted"`
}

type DeviceInvitesResponse struct {
	DeviceID  string         `json:"device_id,omitempty"`
	Invites   []DeviceInvite `json:"invites"`
	Available bool           `json:"available"`
	ShareURL  string         `json:"share_url,omitempty"`
}
