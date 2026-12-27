import type { Room, TransferDestination, TransferRecord } from '@tailconnect/protocol';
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
import type { TailConnectWebRTC } from '../../../lib/webrtc';
import type { WindowDropChoice } from '../../../lib/windowDrop';
import {
  CHUNK_SIZE,
  computeSHA256,
  normalizeDroppedFiles,
  resolveEffectiveDropDestination,
  shouldClearDragOver,
  upsertTransfer,
} from '../sessionHelpers';

const WINDOW_DROP_MAX_FILES = 64;
const MAX_OFFSET_RECONCILE_RETRIES = 2;
const WINDOW_DROP_READY_RETRY_DELAY_MS = 250;
export const MAX_CONCURRENT_DOWNLOADS = 4;

function isTransientUploadStateConflict(err: unknown): boolean {
  return (
    err instanceof ApiError &&
    (err.code === 'offset_mismatch' || err.code === 'transfer_not_approved')
  );
}

export interface UseFileTransfersOptions {
  isHost: boolean;
  activeRoomId: string;
  hostRoom: Room | null;
  viewerRoomId: string;
  viewerParticipantId: string;
  viewerToken: string;
  rtcRef: RefObject<TailConnectWebRTC | null>;
  setNotice: Dispatch<SetStateAction<string | null>>;
  onOpenActivityDrawer: () => void;
}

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
  let retries = checkServerOffset ? MAX_OFFSET_RECONCILE_RETRIES : 0;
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
      if (retries === 0 || !isTransientUploadStateConflict(err)) {
        throw err;
      }
      retries--;
      current = await refresh();
    }
  }
}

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
  const [transferDestinations, setTransferDestinations] = useState<string[]>([]);
  const [dropDestination, setDropDestination] = useState<string>('downloads');

  const pendingViewerFilesRef = useRef<Map<string, File>>(new Map());
  const activeUploadsRef = useRef<Set<string>>(new Set());
  const uploadRunsRef = useRef<Map<string, Promise<boolean>>>(new Map());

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
          if (!(err instanceof ApiError) || err.code !== 'transfer_not_ready') throw err;
          await new Promise((resolve) =>
            window.setTimeout(resolve, WINDOW_DROP_READY_RETRY_DELAY_MS),
          );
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
      if (downloads.size >= MAX_CONCURRENT_DOWNLOADS) {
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

  const handleWindowDrop = useCallback(
    (e: React.DragEvent, resolve: () => Promise<WindowDropChoice>) => {
      e.preventDefault();
      e.stopPropagation();
      setDragOver(false);
      if (!e.dataTransfer.types.includes('Files')) return;
      onOpenActivityDrawer();
      // DataTransfer entries clear once the drop event returns, so start reading synchronously before awaiting resolve().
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
