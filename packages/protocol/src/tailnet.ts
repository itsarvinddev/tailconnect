export interface TailnetCapabilities {
  magic_dns_enabled: boolean;
  https_enabled: boolean;
  funnel_capable: boolean;
  cert_domains?: string[];
  warnings?: string[];
}

export interface TailnetStatusResponse {
  mode: string;
  hostname: string;
  backend_state: string;
  ready: boolean;
  auth_url?: string;
  tailnet_name?: string;
  self_login?: string;
  self_display_name?: string;
  funnel_active: boolean;
  funnel_url?: string;
  listen_addr?: string;
  loopback_proxy_addr?: string;
  tailnet_ips?: string[];
  magic_dns_name?: string;
  capabilities: TailnetCapabilities;
  peer_count: number;
  online_peer_count: number;
}

export interface TailnetPeer {
  id: string;
  hostname: string;
  machine_name?: string;
  dns_name?: string;
  os?: string;
  login_name?: string;
  display_name?: string;
  tailnet_ips?: string[];
  tags?: string[];
  online: boolean;
  active: boolean;
  is_current_machine?: boolean;
  is_tailassist?: boolean;
  can_remote_control?: boolean;
  direct_addr?: string;
  relay?: string;
  last_seen?: string;
}

export interface TailnetPeersResponse {
  peers: TailnetPeer[];
}

export interface TailnetLoginResponse {
  auth_url?: string;
  backend_state: string;
  ready: boolean;
}

export interface TailnetFunnelRequest {
  enabled: boolean;
  room_id?: string;
}

export interface TailnetFunnelSetupResponse {
  ready: boolean;
  url?: string;
}

export interface CreateDeviceInviteRequest {
  multi_use?: boolean;
  allow_exit_node?: boolean;
  email?: string;
}

export interface DeviceInvite {
  id: string;
  invite_url: string;
  created_at: string;
  accepted: boolean;
}

export interface DeviceInvitesResponse {
  device_id?: string;
  invites: DeviceInvite[];
  available?: boolean;
  share_url?: string;
}
