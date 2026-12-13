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
import { ApiError, api } from '../../../lib/api';
import { collectDroppedFiles, type DroppedFile } from '../../../lib/dropEntries';
import { downloadRoomTransfer } from '../../../lib/transferDownload';
import type { TailAssistWebRTC } from '../../../lib/webrtc';
import type { WindowDropChoice } from '../../../lib/windowDrop';
import {
  CHUNK_SIZE,
  computeSHA256,
  normalizeDroppedFiles,
  resolveEffectiveDropDestination,
  shouldClearDragOver,
  upsertTransfer,
} from '../sessionHelpers';

// The host pastes at most this many files into a window at once.
const WINDOW_DROP_MAX_FILES = 64;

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

// WebRTC can close between a committed write and its first or final ack.
// Reconcile only attempted direct uploads, including zero-byte transfers.
export async function uploadRoomFileChunks(
  initial: TransferRecord,
  file: File,
  roomId: string,
  participantId: string,
  token: string,
  checkServerOffset: boolean,
  onUpdate: (record: TransferRecord) => void,
): Promise<TransferRecord> {
  const refresh = async () => {
    const list = await api.listRoomTransfers(roomId, participantId, token);
    const latest = list.transfers.find((item) => item.id === initial.id);
    if (!latest) throw new Error('File transfer is no longer available');
    return latest;
  };

  let current = checkServerOffset ? await refresh() : initial;
  let retries = checkServerOffset ? 2 : 0;
  while (true) {
    const offset = current.bytes_transferred;
    if (
      current.id !== initial.id ||
      current.size_bytes !== file.size ||
      !Number.isSafeInteger(offset) ||
      offset < 0 ||
      offset > file.size
    ) {
      throw new Error('Invalid file transfer progress');
    }
    const stopped = current.status === 'cancelled' || current.status === 'rejected';
    const completed = current.status === 'completed' && offset === file.size;
    const resumable =
      (current.status === 'approved' || current.status === 'in_progress') &&
      (file.size === 0 || offset < file.size);
    if (!stopped && !completed && !resumable) {
      throw new Error('File upload completion could not be confirmed');
    }
    if (current !== initial) onUpdate(current);
    if (stopped || completed) return current;

    const chunk = file.slice(offset, Math.min(offset + CHUNK_SIZE, file.size));
    try {
      current = await api.uploadRoomTransferChunk(
        roomId,
        initial.id,
        participantId,
        token,
        offset,
        chunk,
      );
      if (
        current.status !== 'cancelled' &&
        current.status !== 'rejected' &&
        (current.bytes_transferred !== offset + chunk.size ||
          (file.size === 0 && current.status !== 'completed'))
      ) {
        throw new Error('Unexpected file upload acknowledgment');
      }
    } catch (err) {
      // A final SCTP frame may have landed after the status query.
      if (
        !(err instanceof ApiError) ||
        retries === 0 ||
        (err.code !== 'offset_mismatch' && err.code !== 'transfer_not_approved')
      ) {
        throw err;
      }
      retries--;
      current = await refresh();
    }
  }
}

/**
 * Manages room-scoped file transfers: drag-and-drop stage/drawer handlers, recursive
 * folder drops, host drop-zone probing, P2P DataChannel fast-path + chunked HTTPS
 * upload/resume, host approve/reject/cancel actions, and authenticated downloads.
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
  const activeDownloads = useRef(new Map<string, AbortController>());
  const [downloadingTransferIds, setDownloadingTransferIds] = useState<ReadonlySet<string>>(
    new Set(),
  );
  // Drop zones the controlled host actually offers. Empty until probed, and
  // empty means "stage only" — the viewer then hides the dock entirely.
  const [transferDestinations, setTransferDestinations] = useState<string[]>([]);
  const [dropDestination, setDropDestination] = useState<string>('downloads');

  const pendingViewerFilesRef = useRef<Map<string, File>>(new Map());
  const activeUploadsRef = useRef<Set<string>>(new Set());
  // In-flight uploads by transfer ID, so a second caller can wait for one.
  const uploadRunsRef = useRef<Map<string, Promise<boolean>>>(new Map());

  // A transfer may survive closing the activity panel, but never a change of
  // viewer identity or room. Abort local saves without cancelling shared files.
  useEffect(() => {
    if (!viewerRoomId || viewerRoomId !== activeRoomId || !viewerParticipantId || !viewerToken)
      return;
    const downloads = activeDownloads.current;
    setDownloadingTransferIds((previous) => (previous.size ? new Set() : previous));
    return () => {
      for (const controller of downloads.values()) controller.abort();
      downloads.clear();
    };
  }, [activeRoomId, viewerRoomId, viewerParticipantId, viewerToken]);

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
    async (tr: TransferRecord): Promise<boolean> => {
      const running = uploadRunsRef.current.get(tr.id);
      if (running) return running;
      if (activeUploadsRef.current.has(tr.id)) return false;
      const file = pendingViewerFilesRef.current.get(tr.id);
      if (!file || !viewerRoomId || !viewerParticipantId || !viewerToken) return false;
      activeUploadsRef.current.add(tr.id);
      pendingViewerFilesRef.current.delete(tr.id);
      let settle: (ok: boolean) => void = () => {};
      uploadRunsRef.current.set(
        tr.id,
        new Promise<boolean>((resolve) => {
          settle = resolve;
        }),
      );
      let ok = false;
      setUploadingName(file.name);
      try {
        let checkServerOffset = false;
        let usedDirectP2P = false;

        // Fast path: stream directly over the peer-to-peer WebRTC SCTP
        // `filedata` DataChannel (bypassing Tailscale Funnel cloud relays for
        // cross-account LAN/WAN transfers). Falls back seamlessly to HTTP.
        if (rtcRef.current) {
          const direct = await rtcRef.current.uploadFileDirect(
            tr.id,
            file,
            tr.bytes_transferred,
            (bytes) => {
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
            },
          );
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
          } else if (direct.error && !direct.fallbackToHttp) {
            if (direct.status === 'cancelled' || direct.status === 'rejected') {
              return false;
            }
            throw new Error(direct.error);
          } else {
            checkServerOffset = direct.checkServerOffset === true;
          }
        }

        if (!usedDirectP2P) {
          const final = await uploadRoomFileChunks(
            tr,
            file,
            viewerRoomId,
            viewerParticipantId,
            viewerToken,
            checkServerOffset,
            (upd) => setTransfers((prev) => upsertTransfer(prev, upd)),
          );
          if (final.status !== 'completed') return false;
        }
        ok = true;
        setNotice(
          usedDirectP2P
            ? `Sent "${tr.safe_file_name}" (Direct P2P · SHA-256 verified).`
            : `Sent "${tr.safe_file_name}" (SHA-256 verified).`,
        );
      } catch (err) {
        setNotice(err instanceof Error ? err.message : 'File upload failed');
      } finally {
        activeUploadsRef.current.delete(tr.id);
        uploadRunsRef.current.delete(tr.id);
        settle(ok);
        setUploadingName(null);
      }
      return ok;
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

  // Uploads every file with the window destination, then asks the host to
  // paste them all into the window at the drop point in a single paste.
  const uploadToWindow = useCallback(
    async (dropped: DroppedFile[], choice: WindowDropChoice) => {
      if (!viewerRoomId || !viewerParticipantId || !viewerToken) return;
      const ids: string[] = [];
      for (const { file, relativePath } of dropped) {
        setUploadingName(relativePath || file.name);
        try {
          const hash = await computeSHA256(file);
          const offered = await api.createRoomTransfer(
            viewerRoomId,
            viewerParticipantId,
            viewerToken,
            {
              file_name: file.name,
              size_bytes: file.size,
              mime_type: file.type || 'application/octet-stream',
              expected_sha256: hash,
              destination: 'window',
              ...(relativePath ? { relative_path: relativePath } : {}),
            },
          );
          pendingViewerFilesRef.current.set(offered.id, file);
          setTransfers((prev) => upsertTransfer(prev, offered));
          if (offered.status !== 'approved') {
            setNotice(`Offered "${offered.safe_file_name}" — waiting for host to accept.`);
            return;
          }
          if (!(await streamViewerApprovedFile(offered))) return;
          ids.push(offered.id);
        } catch (err) {
          setNotice(err instanceof Error ? err.message : 'File upload failed');
          return;
        } finally {
          setUploadingName(null);
        }
      }
      const auth = { participantId: viewerParticipantId, token: viewerToken };
      const req = { transfer_ids: ids, x: choice.x, y: choice.y, display_id: 'display-0' };
      try {
        let res: Awaited<ReturnType<typeof api.dropIntoRoomWindow>>;
        try {
          res = await api.dropIntoRoomWindow(viewerRoomId, auth, req);
        } catch (err) {
          // Delivery can finish just after the final upload acknowledgment.
          if (!(err instanceof ApiError) || err.code !== 'transfer_not_ready') throw err;
          await new Promise((resolve) => window.setTimeout(resolve, 250));
          res = await api.dropIntoRoomWindow(viewerRoomId, auth, req);
        }
        const what = res.pasted === 1 ? '1 file' : `${res.pasted} files`;
        setNotice(choice.label ? `Pasted ${what} into ${choice.label}.` : `Pasted ${what}.`);
      } catch (err) {
        setNotice(
          `Could not paste into the window (${err instanceof Error ? err.message : 'failed'}). The files are in the activity list.`,
        );
      }
    },
    [viewerRoomId, viewerParticipantId, viewerToken, streamViewerApprovedFile, setNotice],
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
      if (!viewerRoomId || viewerRoomId !== activeRoomId || !viewerParticipantId || !viewerToken)
        return;
      const downloads = activeDownloads.current;
      const pending = downloads.get(tr.id);
      if (pending) {
        pending.abort();
        return;
      }
      if (downloads.size >= 4) {
        setNotice('Wait for one of the four active downloads to finish.');
        return;
      }
      const controller = new AbortController();
      downloads.set(tr.id, controller);
      setDownloadingTransferIds(new Set(downloads.keys()));
      setNotice(`Downloading "${tr.safe_file_name}"…`);
      try {
        const result = await downloadRoomTransfer({
          transfer: tr,
          roomId: viewerRoomId,
          participantId: viewerParticipantId,
          token: viewerToken,
          rtc: rtcRef.current,
          signal: controller.signal,
          onProgress: (bytes, direct) => {
            if (tr.size_bytes <= 0 || controller.signal.aborted) return;
            const pct = Math.min(100, Math.round((bytes / tr.size_bytes) * 100));
            setNotice(
              `Downloading "${tr.safe_file_name}" (${pct}%${direct ? ' · Direct P2P' : ''})…`,
            );
          },
        });
        if (controller.signal.aborted) return;
        setNotice(
          result === 'saved'
            ? `Saved "${tr.safe_file_name}".`
            : `Check your browser's downloads for "${tr.safe_file_name}".`,
        );
      } catch (err) {
        if (downloads.get(tr.id) !== controller) return;
        if (
          controller.signal.aborted ||
          (err instanceof DOMException && err.name === 'AbortError')
        ) {
          setNotice('Download cancelled.');
        } else {
          setNotice(err instanceof Error ? err.message : 'Unable to download file');
        }
      } finally {
        if (downloads.get(tr.id) === controller) {
          downloads.delete(tr.id);
          setDownloadingTransferIds(new Set(downloads.keys()));
        }
      }
    },
    [activeRoomId, viewerRoomId, viewerParticipantId, viewerToken, rtcRef, setNotice],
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

  // A stage drop outside the zone pills while window drops are available:
  // `resolve` decides between the window, the Desktop zone and the default.
  const handleWindowDrop = useCallback(
    (e: React.DragEvent, resolve: () => Promise<WindowDropChoice>) => {
      e.preventDefault();
      e.stopPropagation();
      setDragOver(false);
      if (!e.dataTransfer.types.includes('Files')) return;
      onOpenActivityDrawer();
      // Read the drop synchronously: its entries are gone once the event ends.
      const files = collectDroppedFiles(e.dataTransfer);
      void Promise.all([files, resolve()])
        .then(([dropped, choice]) => {
          if (dropped.length === 0) return;
          if (choice.decision === 'window' && dropped.length <= WINDOW_DROP_MAX_FILES) {
            return uploadToWindow(dropped, choice);
          }
          const dest =
            choice.decision === 'desktop' && transferDestinations.includes('desktop')
              ? 'desktop'
              : dropDestination;
          return handleFileUpload(dropped, dest);
        })
        .catch((err) =>
          setNotice(err instanceof Error ? err.message : 'Unable to read dropped files'),
        );
    },
    [
      dropDestination,
      transferDestinations,
      handleFileUpload,
      uploadToWindow,
      onOpenActivityDrawer,
      setNotice,
    ],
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
    downloadingTransferIds,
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
    handleWindowDrop,
  };
}
