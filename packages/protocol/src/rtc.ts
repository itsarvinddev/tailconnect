import type { InputEvent } from './input';
import type { MeetParticipant } from './phase3';

export interface PeerQualityStats {
  camera_audience?: 'limited' | 'poor';
  peer_id: string;
  ice_state?: string;
  candidate_type?: string;
  rtt_ms: number;
  packet_loss_ratio: number;
  bitrate_kbps: number;
  relayed_via_derp: boolean;
  quality_profile?: string;
  target_fps?: number;
  active_codec?: string;
  active_hdr?: boolean;
  open_channels?: number;
  quality_override?: string;
  quality_bounded?: boolean;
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
  'laser' | 'stroke_start' | 'stroke_point' | 'stroke_end' | 'undo' | 'clear';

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

export const CURSOR_SHAPE_NAMES = [
  'default',
  'text',
  'pointer',
  'grab',
  'grabbing',
  'crosshair',
  'not-allowed',
  'ew-resize',
  'ns-resize',
  'nesw-resize',
  'nwse-resize',
  'col-resize',
  'row-resize',
  'move',
  'wait',
  'progress',
  'help',
  'context-menu',
  'copy',
  'alias',
  'zoom-in',
  'zoom-out',
] as const;

export type CursorShapeName = (typeof CURSOR_SHAPE_NAMES)[number];

const CURSOR_SHAPE_NAME_SET: ReadonlySet<string> = new Set(CURSOR_SHAPE_NAMES);

export function normalizeCursorShape(name: unknown): CursorShapeName {
  return typeof name === 'string' && CURSOR_SHAPE_NAME_SET.has(name)
    ? (name as CursorShapeName)
    : 'default';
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
  secure_attention?: boolean;
}

export type PreferredVideoCodec = 'auto' | 'av1' | 'h265' | 'h264';

export interface FastPathOffer {
  enabled: boolean;
  transport?: 'tailnet_udp' | 'tailcat_udp' | 'lan_udp';
  udp_port?: number;
  session_token?: number;
  fec_enabled?: boolean;
}

export interface FastStreamSessionResponse {
  enabled: boolean;
  transport: 'tailcat_udp' | 'tailnet_udp' | 'lan_udp';
  udp_port?: number;
  tailcat_udp_port?: number;
  session_token: number;
  aead_key?: string;
  fec_enabled: boolean;
}

export interface StreamPreferences {
  native_resolution?: boolean;
  preferred_codec?: PreferredVideoCodec;
  hdr?: boolean;
  chroma_444?: boolean;
  viewer_supports_hevc?: boolean;
  viewer_supports_hdr?: boolean;
  viewer_supports_av1?: boolean;
  viewer_supports_chroma_444?: boolean;
  active_codec?: string;
  active_hdr?: boolean;
  host_supports_hevc?: boolean;
  host_supports_hdr?: boolean;
  host_supports_av1?: boolean;
  host_supports_chroma_444?: boolean;
  fast_path?: FastPathOffer;
  viewer_refresh_hz?: number;
  low_latency_playout?: boolean;
}

export interface DisplayMatchRequest {
  width: number;
  height: number;
  scale: number;
}

export type DisplayMatchStatus =
  | 'applied'
  | 'already_matched'
  | 'restored'
  | 'nothing_to_restore'
  | 'changed_elsewhere'
  | 'no_exact_mode'
  | 'unsupported'
  | 'refused'
  | 'invalid'
  | 'busy'
  | 'failed';

export interface DisplayMatchResult {
  status: DisplayMatchStatus;
  width?: number;
  height?: number;
  scale?: number;
  refresh_hz?: number;
  can_create_virtual?: boolean;
  restorable?: boolean;
  message?: string;
}

export type ControlMessageKind =
  | 'permission_update'
  | 'control_request'
  | 'panic_cut'
  | 'input_denied'
  | 'input_ack'
  | 'locked_pointer_moved'
  | 'input_reliable'
  | 'quality_request'
  | 'keyframe_request'
  | 'quality_stats'
  | 'quality_override'
  | 'stream_prefs'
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
  | 'display_match'
  | 'display_restore'
  | 'display_match_result'
  | 'latency_request'
  | 'latency_stats'
  | 'room_closed';

export interface LatencyProbe {
  client_sent_ms: number;
  after?: number;
  host_ms?: number;
  native?: boolean;
  next?: number;
  rtp?: number[];
  age_us?: number[];
  send_us?: number[];
  encode_us?: number[];
  bytes?: number[];
  key?: boolean[];
}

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
  stream_prefs?: StreamPreferences;
  room_state?: RoomShareControlState;
  input?: InputEvent;
  stats?: PeerQualityStats;
  annotation?: AnnotationEvent;
  cursor?: RemoteCursorEvent;
  cursor_shape?: CursorShapeEvent;
  display_match?: DisplayMatchRequest;
  display_match_result?: DisplayMatchResult;
  latency?: LatencyProbe;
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
