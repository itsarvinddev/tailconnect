export interface AuditLogEntry {
  id: number;
  session_id?: string;
  actor_id: string;
  action: string;
  detail_json: string;
  created_at: string;
}

export interface AuditLogsResponse {
  logs: AuditLogEntry[];
}

export interface PeerTrustEntry {
  id: string;
  node_stable_id?: string;
  display_name: string;
  tailnet_login?: string;
  trusted: boolean;
  allow_input_default: boolean;
  last_seen_at: string;
  created_at: string;
}

export interface ListPeersResponse {
  peers: PeerTrustEntry[];
}

export interface UpsertTrustedPeerRequest {
  display_name: string;
  tailnet_login: string;
  node_stable_id?: string;
  trusted: boolean;
  allow_input_default?: boolean;
}

export interface UpdatePeerTrustRequest {
  trusted?: boolean;
  allow_input_default?: boolean;
}
