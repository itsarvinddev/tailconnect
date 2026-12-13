import type { ChatMessage } from './chat';
import type { ClipboardEvent } from './clipboard';

export interface CreateTransferRequest {
  room_id?: string;
  sender_peer_id?: string;
  sender_name?: string;
  file_name: string;
  size_bytes: number;
  mime_type?: string;
  expected_sha256?: string;
  /**
   * Drop zone: "downloads" (default), "desktop", or "clipboard". "window" stages
   * the file for a later window drop.
   */
  destination?: TransferDestination;
  /** Preserves the folder structure of a recursive drag-and-drop. */
  relative_path?: string;
}

export type TransferDestination = 'downloads' | 'desktop' | 'clipboard' | 'window';

/** POST /api/rooms/{id}/window-drop/probe, in pointer-input coordinates. */
export interface WindowProbeRequest {
  x: number;
  y: number;
  display_id?: string;
}

export type WindowProbeKind = 'app' | 'desktop' | 'none';

export interface WindowProbeResponse {
  kind: WindowProbeKind;
  /** Application name when kind is "app". */
  label: string;
}

/** POST /api/rooms/{id}/window-drop after every file uploaded with destination "window". */
export interface WindowDropRequest {
  transfer_ids: string[];
  x: number;
  y: number;
  display_id?: string;
}

export interface WindowDropResponse {
  pasted: number;
}

export type TransferStatus =
  | 'offered'
  | 'approved'
  | 'rejected'
  | 'in_progress'
  | 'completed'
  | 'cancelled';

export type TransferOrigin = 'clipboard';

export interface TransferRecord {
  id: string;
  room_id?: string;
  sender_peer_id: string;
  sender_name?: string;
  safe_file_name: string;
  size_bytes: number;
  mime_type: string;
  expected_sha256?: string;
  computed_sha256?: string;
  bytes_transferred: number;
  status: TransferStatus;
  destination?: TransferDestination;
  relative_path?: string;
  delivered_path?: string;
  delivery_error?: string;
  /** `clipboard` when the host staged this file because it was copied there. */
  origin?: TransferOrigin;
  created_at: string;
  updated_at: string;
}

export interface TransferDestinationsResponse {
  destinations: TransferDestination[];
}

export interface ListTransfersResponse {
  transfers: TransferRecord[];
}

export interface ClipboardSyncRequest {
  room_id?: string;
  origin_peer_id?: string;
  mime_type?: string;
  content_base64: string;
  sensitive?: boolean;
}

export interface ClipboardSyncResponse {
  applied: boolean;
  sha256?: string;
  reason?: string;
}

export interface ClipboardStatusResponse {
  last_sha256?: string;
  recent_events: ClipboardEvent[];
  suppressed_loops: number;
  blocked_sensitive: number;
}

export interface SendChatRequest {
  sender_id?: string;
  sender_name?: string;
  body: string;
}

export interface RoomChatResponse {
  room_id: string;
  messages: ChatMessage[];
}

export interface MeetParticipant {
  id: string;
  display_name: string;
  role: string;
  tailnet_login?: string;
  mic_on?: boolean;
  cam_on?: boolean;
}

export interface MeetStatusResponse {
  room_id: string;
  peer_count: number;
  max_peers: number;
  active_track_count: number;
  forwarded_packets: number;
  peer_ids: string[];
  participants?: MeetParticipant[];
}

export interface UpdateCheckResponse {
  current_version: string;
  latest_version?: string;
  update_available: boolean;
  artifact_name?: string;
  artifact_sha256?: string;
  download_url?: string;
  published_at?: string;
  disabled: boolean;
  checked_at: string;
  error?: string;
}

export interface ReadinessCheck {
  id: string;
  title: string;
  ready: boolean;
  required: boolean;
  detail: string;
  guidance?: string;
}

export interface SystemReadinessResponse {
  host_os: string;
  panic_hotkey: string;
  all_ready: boolean;
  checks: ReadinessCheck[];
}

export interface AudioModelPackStatus {
  id: string;
  name: string;
  version: string;
  license: string;
  installed: boolean;
  installing: boolean;
  downloaded_bytes: number;
  total_bytes: number;
  asset_urls?: Record<string, string>;
  error?: string;
}
