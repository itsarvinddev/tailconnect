export const PROTOCOL_VERSION = 1 as const;

export type RoomMode = 'private_tailnet' | 'guest_funnel' | 'direct_network' | 'tailcat';

export type ParticipantRole = 'host' | 'peer' | 'guest';

export type ApprovalState = 'pending_approval' | 'approved' | 'revoked';

export interface Participant {
  id: string;
  display_name: string;
  role: ParticipantRole;
  approval_state: ApprovalState;
  tailnet_login?: string;
  input_granted: boolean;
  joined_at: string;
  updated_at: string;
}

export interface Room {
  id: string;
  title: string;
  mode: RoomMode;
  host_name: string;
  token?: string;
  pin?: string;
  require_pin: boolean;
  direct_remote?: boolean;
  share_path: string;
  created_at: string;
  expires_at: string;
  closed: boolean;
  participants: Participant[];
  pending_count: number;
  approved_count: number;
}

export interface LANInterface {
  interface: string;
  ip: string;
  broadcast: string;
  subnet: string;
  mac?: string;
}

export interface HealthResponse {
  status: string;
  version: string;
  mode: string;
  hostname: string;
  machine_name?: string;
  host_os?: string;
  input_backend?: string;
  input_ready?: boolean;
  input_hint?: string;
  capture_ready?: boolean;
  audio_ready?: boolean;
  screen_recording_ready?: boolean;
  capture_hint?: string;
  backend_state?: string;
  tailnet_ready: boolean;
  funnel_active: boolean;
  funnel_url?: string;
  magic_dns_name?: string;
  tailnet_ips?: string[];
  auth_url?: string;
  embedded_ui: boolean;
  active_rooms: number;
  uptime_sec: number;
  lan?: LANInterface[];
  timestamp: string;
}

export interface CreateRoomRequest {
  title?: string;
  mode?: RoomMode;
  ttl_minutes?: number;
  require_pin?: boolean;
  host_display_name?: string;
  direct_remote?: boolean;
}

export interface UpdateRoomSettingsRequest {
  require_pin?: boolean;
}

export interface RoomInfoResponse {
  room_id: string;
  title: string;
  host_name: string;
  require_pin: boolean;
  direct_remote?: boolean;
  caller_known: boolean;
  caller_display_name?: string;
  caller_login?: string;
}

export interface CreateRoomResponse {
  room: Room;
}

export interface ListRoomsResponse {
  rooms: Room[];
}

export interface JoinRoomRequest {
  token: string;
  pin?: string;
  display_name: string;
  role?: Exclude<ParticipantRole, 'host'>;
}

export interface JoinRoomResponse {
  session_token?: string;
  room_id: string;
  token?: string;
  pin?: string;
  direct_remote?: boolean;
  participant: Participant;
}

export interface JoinByPINRequest {
  pin: string;
  display_name: string;
  role?: Exclude<ParticipantRole, 'host'>;
}

export interface DirectConnectRequest {
  display_name: string;
  direct_remote?: boolean;
}

export interface ApproveParticipantRequest {
  participant_id: string;
  grant_input?: boolean;
}

export interface RevokeParticipantRequest {
  participant_id: string;
  reason?: string;
}

export type SignalType =
  | 'sdp_offer'
  | 'sdp_answer'
  | 'ice_candidate'
  | 'peer_joined'
  | 'peer_left'
  | 'approval_update'
  | 'permission_update'
  | 'chat_message'
  | 'transfer_update'
  | 'clipboard_event'
  | 'quality_override'
  | 'annotation'
  | 'error';

export interface SignalEnvelope<TPayload = unknown> {
  version: typeof PROTOCOL_VERSION;
  type: SignalType;
  room_id: string;
  sender_id: string;
  target_id?: string;
  sent_at: string;
  payload?: TPayload;
}

export interface ErrorResponse {
  error: string;
  code?: string;
}

export interface QualityOverridePayload {
  profile: string;
  bitrate_kbps: number;
  max_width?: number;
  max_height?: number;
  target_fps?: number;
}
