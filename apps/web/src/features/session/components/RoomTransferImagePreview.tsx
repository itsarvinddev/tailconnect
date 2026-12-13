import { useEffect, useRef, useState } from 'react';
import { api } from '../../../lib/api';
import { getApiBasePath } from '../../../lib/remoteTarget';

export interface RoomTransferImagePreviewProps {
  roomId: string;
  transferId: string;
  token: string;
  participantId: string;
  alt: string;
}

// One observer for the feed. Native img lazy loading cannot defer the
// authenticated fetch that creates its object URL.
const previews = new WeakMap<Element, (visible: boolean) => void>();
let observer: IntersectionObserver | undefined;

export function watchRoomTransferImage(
  target: Element,
  { roomId, transferId, token, participantId }: Omit<RoomTransferImagePreviewProps, 'alt'>,
  show: (url: string | null) => void,
) {
  const scope = getApiBasePath();
  let request: AbortController | undefined;
  let url: string | undefined;
  const release = () => {
    request?.abort();
    request = undefined;
    if (url) {
      URL.revokeObjectURL(url);
      url = undefined;
      show(null);
    }
  };
  observer ??= new IntersectionObserver((entries) => {
    for (const entry of entries) previews.get(entry.target)?.(entry.isIntersecting);
  });
  previews.set(target, (visible) => {
    if (!visible || getApiBasePath() !== scope) return release();
    if (request) return;
    request = new AbortController();
    const { signal } = request;
    void api
      .fetchRoomTransferBlob(roomId, transferId, token, participantId, signal)
      .then((blob) => {
        if (signal.aborted || getApiBasePath() !== scope) return;
        url = URL.createObjectURL(blob);
        show(url);
      })
      .catch(() => {
        // The explicit Save button remains available after a preview failure.
      });
  });
  observer.observe(target);
  return () => {
    observer?.unobserve(target);
    previews.delete(target);
    release();
  };
}

export function RoomTransferImagePreview({
  roomId,
  transferId,
  token,
  participantId,
  alt,
}: RoomTransferImagePreviewProps) {
  const target = useRef<HTMLDivElement>(null);
  const [blobUrl, setBlobUrl] = useState<string | null>(null);
  useEffect(() => {
    if (!target.current) return;
    return watchRoomTransferImage(
      target.current,
      { roomId, transferId, token, participantId },
      setBlobUrl,
    );
  }, [roomId, transferId, token, participantId]);

  if (typeof IntersectionObserver !== 'function') return null;
  // Keep the slot stable during eviction so scrolling cannot oscillate
  // between fetching a visible image and hiding it again.
  return (
    <div ref={target} className="h-44 overflow-hidden rounded-md border border-line bg-inset">
      {blobUrl && (
        <a href={blobUrl} target="_blank" rel="noopener noreferrer" className="block h-full">
          <img src={blobUrl} alt={alt} className="h-full w-full object-contain" />
        </a>
      )}
    </div>
  );
}
