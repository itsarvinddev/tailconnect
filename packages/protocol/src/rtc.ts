import type { InputEvent } from './input';
import type { MeetParticipant } from './phase3';

export interface PeerQualityStats {
  peer_id: string;
  ice_state?: string;
  candidate_type?: string;
  rtt_ms: number;
  packet_loss_ratio: number;
  bitrate_kbps: number;
  relayed_via_derp: boolean;
  quality_profile?: string;
  target_fps?: number;
  open_channels?: number;
}

export interface RoomStatsResponse {
  room_id: string;
  peers: PeerQualityStats[];
  panic_count: number;
  input_backend?: string;
  input_ready?: boolean;
  input_hint?: string;
  injected_events?: number;
  last_input_error?: string;
}

export interface UpdatePermissionRequest {
  participant_id: string;
  grant_input: boolean;
}

export interface PanicRevokeResponse {
  panic_count: number;
  revoked_peers: number;
}

export type AnnotationKind =
  | 'laser'
  | 'stroke_start'
  | 'stroke_point'
  | 'stroke_end'
  | 'undo'
  | 'clear';

export interface AnnotationEvent {
  kind: AnnotationKind;
  stroke_id?: string;
  actor_id?: string;
  actor_name?: string;
  color?: string;
  x?: number;
  y?: number;
  sent_at?: string;
}

export interface RemoteCursorEvent {
  actor_id: string;
  actor_name?: string;
  color?: string;
  x: number;
  y: number;
  clicking?: boolean;
  dual_mode?: boolean;
  visible: boolean;
  sent_at?: string;
}

export interface CursorShapeEvent {
  shape: string;
  image_png?: string;
  hotspot_x?: number;
  hotspot_y?: number;
  width?: number;
  height?: number;
}

export interface RoomShareControlState {
  active_sharer_id?: string;
  active_sharer_name?: string;
  active_sharer_can_control?: boolean;
  require_pin?: boolean;
  direct_remote?: boolean;
  control_grants?: Record<string, string[]>;
  members?: MeetParticipant[];
}

export type ControlMessageKind =
  | 'permission_update'
  | 'control_request'
  | 'panic_cut'
  | 'input_denied'
  | 'input_ack'
  | 'input_reliable'
  | 'quality_request'
  | 'quality_stats'
  | 'quality_override'
  | 'display_select'
  | 'annotation'
  | 'room_state'
  | 'screen_share_update'
  | 'peer_control_grant'
  | 'peer_input'
  | 'media_state'
  | 'remote_cursor'
  | 'cursor_shape'
  | 'cursor_visibility'
  | 'room_closed';

export interface ControlMessage {
  kind: ControlMessageKind;
  input_granted?: boolean;
  reason?: string;
  quality_override?: string;
  display_id?: string;
  target_id?: string;
  sender_id?: string;
  sender_name?: string;
  controller_id?: string;
  sharing?: boolean;
  can_remote_control?: boolean;
  mic_on?: boolean;
  cam_on?: boolean;
  show_cursor?: boolean;
  room_state?: RoomShareControlState;
  input?: InputEvent;
  stats?: PeerQualityStats;
  annotation?: AnnotationEvent;
  cursor?: RemoteCursorEvent;
  cursor_shape?: CursorShapeEvent;
  sent_at?: string;
}

export interface ICEServer {
  urls: string[];
  username?: string;
  credential?: string;
}

export interface ICEServersResponse {
  ice_servers: ICEServer[];
}
