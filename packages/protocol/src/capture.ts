export interface DisplayInfo {
  id: string;
  name: string;
  x?: number;
  y?: number;
  width: number;
  height: number;
  scale: number;
  primary: boolean;
}

export interface AudioExclusionPlan {
  mode: string;
  excluded_pids: number[];
  excluded_node_ids?: string[];
  excluded_bundles?: string[];
}

export interface CaptureStatusResponse {
  target_fps?: number;
  bitrate_kbps?: number;
  room_id?: string;
  backend: string;
  display_server: string;
  hardware_encoders: string[];
  audio_backend?: string;
  audio_ready?: boolean;
  audio_exclusion_mode: string;
  excluded_pid: number;
  capture_ready: boolean;
  streaming: boolean;
  recovering?: boolean;
  active_display_id?: string;
  active_codec?: string;
  active_hdr?: boolean;
  hevc_supported?: boolean;
  hdr_supported?: boolean;
  av1_supported?: boolean;
  chroma_444_supported?: boolean;
  frames_sent: number;
  permissions_hint?: string;
  /** Last host cursor shape reported to viewers; empty when none. */
  cursor_shape?: string;
  displays: DisplayInfo[];
  audio_exclusion: AudioExclusionPlan;
}

export interface StartCaptureRequest {
  room_id?: string;
  display_id?: string;
  target_fps?: number;
  max_width?: number;
  max_height?: number;
  codec?: 'auto' | 'av1' | 'h265_hdr' | 'h265' | 'h264' | 'vp8';
  hdr?: boolean;
  chroma_444?: boolean;
  bitrate_kbps?: number;
  audio_enabled?: boolean;
  exclude_self_audio?: boolean;
  allow_test_pattern?: boolean;
  reset_portal_token?: boolean;
}
