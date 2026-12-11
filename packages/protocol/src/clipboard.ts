export interface ClipboardEvent {
  room_id?: string;
  event_id: string;
  origin_peer_id: string;
  mime_type: string;
  content_base64: string;
  byte_size: number;
  sha256: string;
  sensitive: boolean;
  sent_at: string;
}
