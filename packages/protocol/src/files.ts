export type FileTransferKind = 'offer' | 'accept' | 'reject' | 'progress' | 'complete' | 'cancel';

export interface FileTransferEvent {
  kind: FileTransferKind;
  transfer_id: string;
  file_name?: string;
  size_bytes?: number;
  mime_type?: string;
  sha256?: string;
  bytes_transferred?: number;
  reason?: string;
}
