import type { Room, TransferDestination, TransferRecord } from '@tailassist/protocol';
import type React from 'react';
import {
  type Dispatch,
  type RefObject,
  type SetStateAction,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
} from 'react';
import { api } from '../../../lib/api';
import { collectDroppedFiles, type DroppedFile } from '../../../lib/dropEntries';
import type { TailAssistWebRTC } from '../../../lib/webrtc';
import {
  CHUNK_SIZE,
  computeSHA256,
  normalizeDroppedFiles,
  resolveEffectiveDropDestination,
  shouldClearDragOver,
  upsertTransfer,
} from '../sessionHelpers';

export interface UseFileTransfersOptions {
  isHost: boolean;
  activeRoomId: string;
  hostRoom: Room | null;
  viewerRoomId: string;
  viewerParticipantId: string;
  viewerToken: string;
  rtcRef: RefObject<TailAssistWebRTC | null>;
  setNotice: Dispatch<SetStateAction<string | null>>;
  onOpenActivityDrawer: () => void;
}

/**
 * Manages room-scoped file transfers: drag-and-drop stage/drawer handlers, recursive
 * folder drops, host drop-zone probing, P2P DataChannel fast-path + chunked HTTPS
 * upload/resume, host approve/reject/cancel actions, and authenticated Blob downloads.
 */
export function useFileTransfers({
  isHost,
  activeRoomId,
  hostRoom,
  viewerRoomId,
  viewerParticipantId,
  viewerToken,
  rtcRef,
  setNotice,
  onOpenActivityDrawer,
}: UseFileTransfersOptions) {
  const [transfers, setTransfers] = useState<TransferRecord[]>([]);
  const [uploadingName, setUploadingName] = useState<string | null>(null);
  const [dragOver, setDragOver] = useState(false);
  const [downloadingTransferId, setDownloadingTransferId] = useState<string | null>(null);
  // Drop zones the controlled host actually offers. Empty until probed, and
  // empty means "stage only" — the viewer then hides the dock entirely.
  const [transferDestinations, setTransferDestinations] = useState<string[]>([]);
  const [dropDestination, setDropDestination] = useState<string>('downloads');

  const pendingViewerFilesRef = useRef<Map<string, File>>(new Map());
  const activeUploadsRef = useRef<Set<string>>(new Set());
  const downloadCleanupRef = useRef<Array<{ timer: number; url: string }>>([]);

  useEffect(() => {
    return () => {
      for (const entry of downloadCleanupRef.current) {
        window.clearTimeout(entry.timer);
        URL.revokeObjectURL(entry.url);
      }
      downloadCleanupRef.current = [];
    };
  }, []);

  // Ask the controlled host which drop zones it offers. Host-originated drops
  // share files with viewers rather than delivering back onto the host itself,
  // so only joined viewers probe and display host-side drop zones.
  useEffect(() => {
    if (isHost || !activeRoomId || !viewerRoomId || !viewerParticipantId || !viewerToken) {
      setTransferDestinations([]);
      return;
    }
    let cancelled = false;
    void api
      .getTransferDestinations(viewerRoomId, {
        participantId: viewerParticipantId,
        token: viewerToken,
      })
      .then((res) => {
        if (cancelled) return;
        const list = res?.destinations ?? [];
        setTransferDestinations(list);
        if (list.length > 0 && !list.includes('downloads')) setDropDestination(list[0]);
      })
      .catch(() => {
        if (!cancelled) setTransferDestinations([]);
      });
    return () => {
      cancelled = true;
    };
  }, [isHost, activeRoomId, viewerRoomId, viewerParticipantId, viewerToken]);

  const streamViewerApprovedFile = useCallback(
    async (tr: TransferRecord) => {
      if (activeUploadsRef.current.has(tr.id)) return;
      const file = pendingViewerFilesRef.current.get(tr.id);
      if (!file || !viewerRoomId || !viewerParticipantId || !viewerToken) return;
      activeUploadsRef.current.add(tr.id);
      pendingViewerFilesRef.current.delete(tr.id);
      setUploadingName(file.name);
      try {
        let offset = tr.bytes_transferred;
        let usedDirectP2P = false;

        // Fast path: stream directly over the peer-to-peer WebRTC SCTP
        // `filedata` DataChannel (bypassing Tailscale Funnel cloud relays for
        // cross-account LAN/WAN transfers). Falls back seamlessly to HTTP.
        if (rtcRef.current) {
          const direct = await rtcRef.current.uploadFileDirect(tr.id, file, offset, (bytes) => {
            setTransfers((prev) =>
              prev.map((item) =>
                item.id === tr.id && item.status !== 'completed'
                  ? {
                      ...item,
                      status: 'in_progress',
                      bytes_transferred: Math.max(item.bytes_transferred, bytes),
                    }
                  : item,
              ),
            );
          });
          if (direct.completed) {
            usedDirectP2P = true;
            setTransfers((prev) =>
              prev.map((item) =>
                item.id === tr.id
                  ? {
                      ...item,
                      status: 'completed',
                      bytes_transferred: file.size,
                    }
                  : item,
              ),
            );
            offset = file.size;
          } else if (direct.error && !direct.fallbackToHttp) {
            if (direct.status === 'cancelled' || direct.status === 'rejected') {
              return;
            }
            throw new Error(direct.error);
          } else {
            offset = Math.max(offset, direct.bytes);
            if (offset > tr.bytes_transferred && offset < file.size) {
              // Confirm exact server-committed offset before resuming over HTTP.
              const list = await api
                .listRoomTransfers(viewerRoomId, viewerParticipantId, viewerToken)
                .catch(() => null);
              const latest = list?.transfers?.find((item) => item.id === tr.id);
              if (latest) {
                setTransfers((prev) => upsertTransfer(prev, latest));
                if (latest.status === 'completed') {
                  usedDirectP2P = true;
                  offset = file.size;
                } else if (latest.status === 'cancelled' || latest.status === 'rejected') {
                  return;
                } else {
                  offset = latest.bytes_transferred;
                }
              }
            }
          }
        }

        if (!usedDirectP2P) {
          if (file.size === 0) {
            const upd = await api.uploadRoomTransferChunk(
              viewerRoomId,
              tr.id,
              viewerParticipantId,
              viewerToken,
              0,
              new Blob([]),
            );
            setTransfers((prev) => upsertTransfer(prev, upd));
          } else {
            while (offset < file.size) {
              const slice = file.slice(offset, Math.min(offset + CHUNK_SIZE, file.size));
              const upd = await api.uploadRoomTransferChunk(
                viewerRoomId,
                tr.id,
                viewerParticipantId,
                viewerToken,
                offset,
                slice,
              );
              offset = upd.bytes_transferred;
              setTransfers((prev) => upsertTransfer(prev, upd));
              if (upd.status === 'cancelled' || upd.status === 'rejected') {
                return;
              }
            }
          }
        }
        setNotice(
          usedDirectP2P
            ? `Sent "${tr.safe_file_name}" (Direct P2P · SHA-256 verified).`
            : `Sent "${tr.safe_file_name}" (SHA-256 verified).`,
        );
      } catch (err) {
        setNotice(err instanceof Error ? err.message : 'File upload failed');
      } finally {
        activeUploadsRef.current.delete(tr.id);
        setUploadingName(null);
      }
    },
    [viewerRoomId, viewerParticipantId, viewerToken, rtcRef, setNotice],
  );

  const reconcileViewerTransfers = useCallback(
    (list: TransferRecord[]) => {
      setTransfers(list);
      for (const tr of list) {
        if (tr.status === 'approved' && pendingViewerFilesRef.current.has(tr.id)) {
          void streamViewerApprovedFile(tr);
        } else if (
          (tr.status === 'rejected' || tr.status === 'cancelled') &&
          pendingViewerFilesRef.current.has(tr.id)
        ) {
          pendingViewerFilesRef.current.delete(tr.id);
        }
      }
    },
    [streamViewerApprovedFile],
  );

  const handleIncomingViewerTransfer = useCallback(
    (tr: TransferRecord) => {
      setTransfers((prev) => upsertTransfer(prev, tr));
      if (tr.status === 'approved' && pendingViewerFilesRef.current.has(tr.id)) {
        void streamViewerApprovedFile(tr);
      }
    },
    [streamViewerApprovedFile],
  );

  const hasPendingViewerFiles = useCallback(() => pendingViewerFilesRef.current.size > 0, []);

  // Room-scoped resumable File Upload (Host & Viewer, click, paste, or drag-and-drop!)
  const handleFileUpload = useCallback(
    async (input: FileList | File[] | DroppedFile[] | null, destination?: string) => {
      if (!input || input.length === 0 || !activeRoomId) return;
      const dropped = normalizeDroppedFiles(input);
      const dest = resolveEffectiveDropDestination(isHost, destination, transferDestinations);

      for (const { file, relativePath } of dropped) {
        setUploadingName(relativePath || file.name);
        try {
          const hash = await computeSHA256(file);
          if (isHost && hostRoom) {
            const created = await api.createTransfer({
              room_id: hostRoom.id,
              sender_peer_id: 'p_host',
              sender_name: hostRoom.host_name,
              file_name: file.name,
              size_bytes: file.size,
              mime_type: file.type || 'application/octet-stream',
              expected_sha256: hash,
              ...(relativePath ? { relative_path: relativePath } : {}),
            });
            setTransfers((prev) => upsertTransfer(prev, created));
            if (created.status !== 'approved') {
              await api.approveTransfer(created.id);
            }
            let offset = 0;
            if (file.size === 0) {
              const upd = await api.uploadTransferChunk(created.id, 0, new Blob([]));
              setTransfers((prev) => upsertTransfer(prev, upd));
            } else {
              while (offset < file.size) {
                const slice = file.slice(offset, Math.min(offset + CHUNK_SIZE, file.size));
                const upd = await api.uploadTransferChunk(created.id, offset, slice);
                offset = upd.bytes_transferred;
                setTransfers((prev) => upsertTransfer(prev, upd));
                if (upd.status === 'cancelled' || upd.status === 'rejected') {
                  break;
                }
              }
            }
            setNotice(`Shared "${created.safe_file_name}" with the room.`);
          } else if (viewerRoomId && viewerParticipantId && viewerToken) {
            const offered = await api.createRoomTransfer(
              viewerRoomId,
              viewerParticipantId,
              viewerToken,
              {
                file_name: file.name,
                size_bytes: file.size,
                mime_type: file.type || 'application/octet-stream',
                expected_sha256: hash,
                ...(dest ? { destination: dest as TransferDestination } : {}),
                ...(relativePath ? { relative_path: relativePath } : {}),
              },
            );
            pendingViewerFilesRef.current.set(offered.id, file);
            setTransfers((prev) => upsertTransfer(prev, offered));
            if (offered.status === 'approved') {
              void streamViewerApprovedFile(offered);
            } else {
              setNotice(`Offered "${offered.safe_file_name}" — waiting for host to accept.`);
            }
          }
        } catch (err) {
          setNotice(err instanceof Error ? err.message : 'File upload failed');
        } finally {
          setUploadingName(null);
        }
      }
    },
    [
      activeRoomId,
      isHost,
      transferDestinations,
      hostRoom,
      viewerRoomId,
      viewerParticipantId,
      viewerToken,
      streamViewerApprovedFile,
      setNotice,
    ],
  );

  const handleHostTransferDecision = useCallback(
    async (transferId: string, accept: boolean) => {
      try {
        const updated = accept
          ? await api.approveTransfer(transferId)
          : await api.rejectTransfer(transferId);
        setTransfers((prev) => upsertTransfer(prev, updated));
      } catch (err) {
        setNotice(err instanceof Error ? err.message : 'Unable to update transfer');
      }
    },
    [setNotice],
  );

  const handleCancelTransfer = useCallback(
    async (transferId: string) => {
      try {
        const updated = isHost
          ? await api.cancelTransfer(transferId)
          : await api.cancelRoomTransfer(
              viewerRoomId,
              transferId,
              viewerParticipantId,
              viewerToken,
            );
        pendingViewerFilesRef.current.delete(transferId);
        setTransfers((prev) => upsertTransfer(prev, updated));
      } catch (err) {
        setNotice(err instanceof Error ? err.message : 'Unable to cancel transfer');
      }
    },
    [isHost, viewerRoomId, viewerParticipantId, viewerToken, setNotice],
  );

  const handleDownloadRoomTransfer = useCallback(
    async (tr: TransferRecord) => {
      if (
        !viewerRoomId ||
        !viewerParticipantId ||
        !viewerToken ||
        downloadingTransferId === tr.id
      ) {
        return;
      }
      setDownloadingTransferId(tr.id);
      setNotice(`Downloading "${tr.safe_file_name}"…`);
      try {
        let blob: Blob | null = null;
        if (rtcRef.current) {
          blob = await rtcRef.current.downloadFileDirect(
            tr.id,
            tr.size_bytes,
            tr.mime_type,
            (bytes) => {
              if (tr.size_bytes > 0) {
                const pct = Math.min(100, Math.round((bytes / tr.size_bytes) * 100));
                setNotice(`Downloading "${tr.safe_file_name}" (${pct}% · Direct P2P)…`);
              }
            },
          );
        }
        if (!blob) {
          blob = await api.fetchRoomTransferBlob(
            viewerRoomId,
            tr.id,
            viewerToken,
            viewerParticipantId,
          );
        }
        const objectUrl = URL.createObjectURL(blob);
        const link = document.createElement('a');
        link.href = objectUrl;
        link.download = tr.safe_file_name;
        link.rel = 'noopener noreferrer';
        document.body.appendChild(link);
        link.click();
        link.remove();
        const timer = window.setTimeout(() => {
          URL.revokeObjectURL(objectUrl);
          downloadCleanupRef.current = downloadCleanupRef.current.filter(
            (e) => e.url !== objectUrl,
          );
        }, 10_000);
        downloadCleanupRef.current.push({ timer, url: objectUrl });
      } catch (err) {
        setNotice(err instanceof Error ? err.message : 'Unable to download file');
      } finally {
        setDownloadingTransferId((curr) => (curr === tr.id ? null : curr));
      }
    },
    [viewerRoomId, viewerParticipantId, viewerToken, downloadingTransferId, rtcRef, setNotice],
  );

  // Drag-and-drop handlers for Stage & Files drawer
  const handleStageDragOver = useCallback((e: React.DragEvent) => {
    if (e.dataTransfer.types.includes('Files')) {
      e.preventDefault();
      e.dataTransfer.dropEffect = 'copy';
      setDragOver(true);
    }
  }, []);

  const handleStageDragLeave = useCallback((e: React.DragEvent) => {
    if (shouldClearDragOver(e.currentTarget, e.relatedTarget)) {
      setDragOver(false);
    }
  }, []);

  const handleDropFiles = useCallback(
    (e: React.DragEvent, destination?: string) => {
      e.preventDefault();
      e.stopPropagation();
      setDragOver(false);
      if (!e.dataTransfer.types.includes('Files')) return;
      onOpenActivityDrawer();
      const effectiveDest = isHost ? undefined : (destination ?? dropDestination);
      void collectDroppedFiles(e.dataTransfer)
        .then((dropped) => {
          if (dropped.length > 0) void handleFileUpload(dropped, effectiveDest);
        })
        .catch((err) =>
          setNotice(err instanceof Error ? err.message : 'Unable to read dropped files'),
        );
    },
    [isHost, dropDestination, handleFileUpload, onOpenActivityDrawer, setNotice],
  );

  const handleStageDrop = useCallback(
    (e: React.DragEvent) => {
      handleDropFiles(e);
    },
    [handleDropFiles],
  );

  const incomingFileOffers = useMemo(
    () => transfers.filter((t) => t.status === 'offered' && t.sender_peer_id !== 'p_host'),
    [transfers],
  );

  return {
    transfers,
    setTransfers,
    uploadingName,
    dragOver,
    downloadingTransferId,
    transferDestinations,
    dropDestination,
    setDropDestination,
    incomingFileOffers,
    streamViewerApprovedFile,
    reconcileViewerTransfers,
    handleIncomingViewerTransfer,
    hasPendingViewerFiles,
    handleFileUpload,
    handleHostTransferDecision,
    handleCancelTransfer,
    handleDownloadRoomTransfer,
    handleStageDragOver,
    handleStageDragLeave,
    handleDropFiles,
    handleStageDrop,
  };
}
