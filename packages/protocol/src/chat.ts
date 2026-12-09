export interface ChatMessage {
  message_id: string;
  room_id: string;
  sender_id: string;
  sender_name: string;
  body: string;
  sent_at: string;
}
