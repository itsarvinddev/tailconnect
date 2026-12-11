import { useEffect, useState } from 'react';
import { api } from '../../../lib/api';

export interface RoomTransferImagePreviewProps {
  roomId: string;
  transferId: string;
  token: string;
  participantId: string;
  alt: string;
}

/**
 * Authenticated Blob URL image preview for viewer-side completed image transfers.
 * Aborts in-flight fetches and revokes object URLs cleanly on unmount or prop change.
 */
export function RoomTransferImagePreview({
  roomId,
  transferId,
  token,
  participantId,
  alt,
}: RoomTransferImagePreviewProps) {
  const [blobUrl, setBlobUrl] = useState<string | null>(null);

  useEffect(() => {
    const controller = new AbortController();
    let objectUrl: string | null = null;
    void api
      .fetchRoomTransferBlob(roomId, transferId, token, participantId, controller.signal)
      .then((blob) => {
        if (controller.signal.aborted) return;
        objectUrl = URL.createObjectURL(blob);
        setBlobUrl(objectUrl);
      })
      .catch(() => {
        // Preview failed or aborted; Save button remains available.
      });
    return () => {
      controller.abort();
      if (objectUrl) {
        URL.revokeObjectURL(objectUrl);
      }
    };
  }, [roomId, transferId, token, participantId]);

  if (!blobUrl) return null;
  return (
    <a
      href={blobUrl}
      target="_blank"
      rel="noopener noreferrer"
      className="block overflow-hidden rounded-md border border-line bg-inset"
    >
      <img src={blobUrl} alt={alt} loading="lazy" className="max-h-44 w-full object-contain" />
    </a>
  );
}
