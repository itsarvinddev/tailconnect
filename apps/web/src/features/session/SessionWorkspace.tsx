import type {
  ChatMessage,
  InputEvent,
  Room,
  TailnetStatusResponse,
  TransferRecord,
} from '@tailassist/protocol';
import {
  ArrowLeft,
  Check,
  ClipboardCheck,
  Copy,
  Download,
  Expand,
  FileUp,
  FolderSync,
  Maximize2,
  MessageSquare,
  MonitorOff,
  MonitorUp,
  MousePointer2,
  OctagonAlert,
  Send,
  ShieldCheck,
  UserCheck,
  Users,
  UserX,
  X,
} from 'lucide-react';
import { useCallback, useEffect, useRef, useState } from 'react';
import { ApiError, api } from '../../lib/api';
import {
  browserButtonToProtocol,
  browserKeyToHID,
  extractModifiers,
  normalizePointerInViewport,
} from '../../lib/hid';
import {
  type HostScreenShareState,
  TailAssistHostSharer,
  TailAssistWebRTC,
  type WebRTCSessionSnapshot,
} from '../../lib/webrtc';

type DrawerTab = 'people' | 'chat' | 'files' | 'clipboard' | null;

interface SessionWorkspaceProps {
  /** Host mode: live Room from Host state */
  hostRoom?: Room | null;
  tailnetStatus?: TailnetStatusResponse | null;
  autoStartShare?: boolean;
  onAutoShareHandled?: () => void;
  onBackHome?: () => void;
  onRoomsChanged?: () => Promise<void>;

  /** Viewer / Guest mode */
  viewerSession?: {
    roomId: string;
    participantId: string;
    token: string;
    displayName?: string;
  } | null;
  onLeaveViewer?: () => void;
}

const INITIAL_RTC: WebRTCSessionSnapshot = {
  wsState: 'closed',
  connectionState: 'idle',
  iceState: 'new',
  openChannels: [],
  inputGranted: false,
  inputDeniedCount: 0,
  qualityOverride: 'auto',
  hostStats: null,
  localRttMs: null,
  localCandidateType: '',
  relayed: false,
  lastControlNotice: null,
  error: null,
};

const CHUNK_SIZE = 256 * 1024;

function encodeUTF8Base64(text: string): string {
  const bytes = new TextEncoder().encode(text);
  let binary = '';
  for (const b of bytes) binary += String.fromCharCode(b);
  return btoa(binary);
}

async function computeSHA256(file: File): Promise<string | undefined> {
  if (!window.crypto?.subtle) return undefined;
  const buf = await file.arrayBuffer();
  const digest = await window.crypto.subtle.digest('SHA-256', buf);
  return Array.from(new Uint8Array(digest))
    .map((b) => b.toString(16).padStart(2, '0'))
    .join('');
}

export function SessionWorkspace({
  hostRoom = null,
  tailnetStatus = null,
  autoStartShare = false,
  onAutoShareHandled,
  onBackHome,
  onRoomsChanged,
  viewerSession = null,
  onLeaveViewer,
}: SessionWorkspaceProps) {
  const isHost = Boolean(hostRoom) && !viewerSession;
  const activeRoomId = hostRoom?.id ?? viewerSession?.roomId ?? '';

  const [drawer, setDrawer] = useState<DrawerTab>(null);
  const [copiedKey, setCopiedKey] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [busyId, setBusyId] = useState<string | null>(null);

  // Host native browser screen share state (getDisplayMedia -> p_host_share -> Pion VP8 relay)
  const [shareState, setShareState] = useState<HostScreenShareState>({
    active: false,
    connecting: false,
    connectionState: 'idle',
    error: null,
  });
  const [hostPreviewStream, setHostPreviewStream] = useState<MediaStream | null>(null);
  const sharerRef = useRef<TailAssistHostSharer | null>(null);
  const hostVideoRef = useRef<HTMLVideoElement | null>(null);

  // Viewer WebRTC state
  const [rtcSnap, setRtcSnap] = useState<WebRTCSessionSnapshot>(INITIAL_RTC);
  const [remoteVideoReady, setRemoteVideoReady] = useState(false);
  const [fitMode, setFitMode] = useState<'fit' | 'native'>('fit');
  const rtcRef = useRef<TailAssistWebRTC | null>(null);
  const remoteVideoRef = useRef<HTMLVideoElement | null>(null);
  const stageRef = useRef<HTMLDivElement | null>(null);
  const keyTrapRef = useRef<HTMLInputElement | null>(null);
  const lastMoveRef = useRef(0);

  // Drawer state: Chat, Files, Clipboard
  const [messages, setMessages] = useState<ChatMessage[]>([]);
  const [chatDraft, setChatDraft] = useState('');
  const [transfers, setTransfers] = useState<TransferRecord[]>([]);
  const [clipboardText, setClipboardText] = useState('');
  const [clipboardMsg, setClipboardMsg] = useState<string | null>(null);
  const fileInputRef = useRef<HTMLInputElement | null>(null);

  // Host sharer lifecycle
  const startHostScreenShare = useCallback(async () => {
    if (!hostRoom?.token) return;
    setNotice(null);
    sharerRef.current?.stop();
    const sharer = new TailAssistHostSharer({
      roomId: hostRoom.id,
      token: hostRoom.token,
      onStateChange: setShareState,
      onLocalStream: setHostPreviewStream,
    });
    sharerRef.current = sharer;
    await sharer.start();
  }, [hostRoom?.id, hostRoom?.token]);

  const stopHostScreenShare = useCallback(() => {
    sharerRef.current?.stop();
    sharerRef.current = null;
  }, []);

  useEffect(() => {
    if (isHost && autoStartShare && hostRoom) {
      onAutoShareHandled?.();
      void startHostScreenShare();
    }
  }, [isHost, autoStartShare, hostRoom, onAutoShareHandled, startHostScreenShare]);

  useEffect(() => {
    return () => {
      sharerRef.current?.stop();
      sharerRef.current = null;
    };
  }, []);

  useEffect(() => {
    const el = hostVideoRef.current;
    if (!el) return;
    el.srcObject = hostPreviewStream;
    if (hostPreviewStream) {
      void el.play().catch(() => {});
    }
  }, [hostPreviewStream]);

  // Viewer WebRTC lifecycle — depends strictly on primitive IDs so parent polls
  // never tear down or blink an active WebRTC stream.
  const viewerRoomId = viewerSession?.roomId ?? '';
  const viewerParticipantId = viewerSession?.participantId ?? '';
  const viewerToken = viewerSession?.token ?? '';

  useEffect(() => {
    if (!viewerRoomId || !viewerParticipantId || !viewerToken) return;
    setRemoteVideoReady(false);
    const client = new TailAssistWebRTC({
      roomId: viewerRoomId,
      participantId: viewerParticipantId,
      token: viewerToken,
      onSnapshot: setRtcSnap,
      onRemoteStream: (stream) => {
        const el = remoteVideoRef.current;
        if (!el) return;
        if (el.srcObject !== stream) {
          el.srcObject = stream;
        }
        if (el.paused) {
          void el.play().catch(() => {});
        }
      },
      onChatMessage: (msg) => {
        setMessages((prev) =>
          prev.some((m) => m.message_id === msg.message_id) ? prev : [...prev, msg],
        );
      },
    });
    rtcRef.current = client;
    client.connect();
    return () => {
      client.disconnect();
      rtcRef.current = null;
    };
  }, [viewerRoomId, viewerParticipantId, viewerToken]);

  // Release held remote inputs whenever viewer tab loses focus.
  useEffect(() => {
    if (isHost) return;
    const onBlur = () => {
      if (rtcRef.current && rtcSnap.inputGranted) {
        rtcRef.current.sendInput({ kind: 'release_all' });
      }
    };
    window.addEventListener('blur', onBlur);
    return () => window.removeEventListener('blur', onBlur);
  }, [isHost, rtcSnap.inputGranted]);

  // Host drawer polling (chat & files only when that drawer is open)
  useEffect(() => {
    if (!isHost || !activeRoomId) return;
    if (drawer === 'chat') {
      const loadChat = async () => {
        try {
          const res = await api.getRoomChat(activeRoomId);
          setMessages(res.messages ?? []);
        } catch {
          // ignore
        }
      };
      void loadChat();
      const t = window.setInterval(() => void loadChat(), 3000);
      return () => window.clearInterval(t);
    }
    if (drawer === 'files') {
      const loadFiles = async () => {
        try {
          const res = await api.listTransfers();
          setTransfers(res.transfers ?? []);
        } catch {
          // ignore
        }
      };
      void loadFiles();
      const t = window.setInterval(() => void loadFiles(), 4000);
      return () => window.clearInterval(t);
    }
  }, [isHost, activeRoomId, drawer]);

  const handleCopy = async (key: string, text: string) => {
    try {
      await navigator.clipboard.writeText(text);
      setCopiedKey(key);
      window.setTimeout(() => setCopiedKey((c) => (c === key ? null : c)), 1600);
    } catch {
      // ignore
    }
  };

  // Host actions
  const handleApprove = async (participantId: string, grantInput: boolean) => {
    if (!hostRoom) return;
    setBusyId(participantId);
    try {
      await api.approveParticipant(hostRoom.id, {
        participant_id: participantId,
        grant_input: grantInput,
      });
      await onRoomsChanged?.();
    } catch (err) {
      setNotice(err instanceof Error ? err.message : 'Approval failed');
    } finally {
      setBusyId(null);
    }
  };

  const handleToggleControl = async (participantId: string, nextGrant: boolean) => {
    if (!hostRoom) return;
    setBusyId(participantId);
    try {
      await api.updatePermission(hostRoom.id, {
        participant_id: participantId,
        grant_input: nextGrant,
      });
      await onRoomsChanged?.();
    } catch (err) {
      setNotice(err instanceof Error ? err.message : 'Permission update failed');
    } finally {
      setBusyId(null);
    }
  };

  const handleRevoke = async (participantId: string) => {
    if (!hostRoom) return;
    setBusyId(participantId);
    try {
      await api.revokeParticipant(hostRoom.id, {
        participant_id: participantId,
        reason: 'Removed by host',
      });
      await onRoomsChanged?.();
    } catch (err) {
      setNotice(err instanceof Error ? err.message : 'Remove failed');
    } finally {
      setBusyId(null);
    }
  };

  const handlePanicCut = async () => {
    try {
      await api.panicRevoke();
      await onRoomsChanged?.();
      setNotice('All remote input control immediately revoked.');
    } catch (err) {
      setNotice(err instanceof Error ? err.message : 'Panic cut failed');
    }
  };

  const handleEndSession = async () => {
    if (!hostRoom) return;
    stopHostScreenShare();
    try {
      await api.closeRoom(hostRoom.id);
      await onRoomsChanged?.();
      onBackHome?.();
    } catch (err) {
      setNotice(err instanceof Error ? err.message : 'Unable to end session');
    }
  };

  // Chat submit (Host REST or Viewer DataChannel)
  const handleSendChat = async (e: React.FormEvent) => {
    e.preventDefault();
    const trimmed = chatDraft.trim();
    if (!trimmed) return;
    if (isHost && hostRoom) {
      try {
        const sent = await api.sendRoomChat(hostRoom.id, {
          sender_id: 'p_host',
          sender_name: `${hostRoom.host_name} (Host)`,
          body: trimmed,
        });
        setMessages((prev) => [...prev, sent]);
        setChatDraft('');
      } catch (err) {
        setNotice(err instanceof Error ? err.message : 'Send failed');
      }
    } else if (viewerSession && rtcRef.current) {
      const name = viewerSession.displayName || 'Viewer';
      if (rtcRef.current.sendChat(trimmed, name)) {
        setMessages((prev) => [
          ...prev,
          {
            message_id: `local_${Date.now()}`,
            room_id: viewerSession.roomId,
            sender_id: viewerSession.participantId,
            sender_name: `${name} (You)`,
            body: trimmed,
            sent_at: new Date().toISOString(),
          },
        ]);
        setChatDraft('');
      }
    }
  };

  // File upload (Host)
  const handleFileUpload = async (fileList: FileList | null) => {
    if (!fileList || !isHost) return;
    for (const file of Array.from(fileList)) {
      try {
        const hash = await computeSHA256(file);
        const created = await api.createTransfer({
          sender_peer_id: 'p_host',
          file_name: file.name,
          size_bytes: file.size,
          mime_type: file.type || 'application/octet-stream',
          expected_sha256: hash,
        });
        await api.approveTransfer(created.id);
        let offset = 0;
        if (file.size === 0) {
          await api.uploadTransferChunk(created.id, 0, new Blob([]));
        } else {
          while (offset < file.size) {
            const slice = file.slice(offset, Math.min(offset + CHUNK_SIZE, file.size));
            const upd = await api.uploadTransferChunk(created.id, offset, slice);
            offset = upd.bytes_transferred;
          }
        }
        const refreshed = await api.listTransfers();
        setTransfers(refreshed.transfers ?? []);
      } catch (err) {
        setNotice(err instanceof Error ? err.message : 'File upload failed');
      }
    }
  };

  // Clipboard sync (Host)
  const handleSyncClipboard = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!clipboardText.trim() || !isHost) return;
    try {
      const resp = await api.syncClipboard({
        room_id: activeRoomId,
        origin_peer_id: 'p_host',
        mime_type: 'text/plain',
        content_base64: encodeUTF8Base64(clipboardText),
      });
      setClipboardMsg(resp.applied ? 'Synced safely to viewers' : `Skipped (${resp.reason})`);
      setClipboardText('');
    } catch (err) {
      if (err instanceof ApiError && err.status === 422) {
        setClipboardMsg('Blocked sensitive content');
      } else {
        setClipboardMsg(err instanceof Error ? err.message : 'Sync failed');
      }
    }
  };

  // Viewer HID handlers (only active when host explicitly granted control)
  const canControl = !isHost && rtcSnap.connectionState === 'connected' && rtcSnap.inputGranted;

  const sendHID = (ev: InputEvent) => {
    if (!canControl || !rtcRef.current) return;
    rtcRef.current.sendInput(ev);
  };

  const handlePointerMove = (e: React.PointerEvent<HTMLDivElement>) => {
    if (!canControl) return;
    const now = performance.now();
    if (now - lastMoveRef.current < 16) return;
    lastMoveRef.current = now;
    const rect = e.currentTarget.getBoundingClientRect();
    const vid = remoteVideoRef.current;
    const c = normalizePointerInViewport(
      e.clientX,
      e.clientY,
      rect,
      vid?.videoWidth ?? 0,
      vid?.videoHeight ?? 0,
    );
    sendHID({ kind: 'mouse_move', display_id: 'display-0', x: c.x, y: c.y });
  };

  const handlePointerButton = (e: React.PointerEvent<HTMLDivElement>, pressed: boolean) => {
    if (!canControl) return;
    if (pressed) {
      keyTrapRef.current?.focus();
      try {
        e.currentTarget.setPointerCapture(e.pointerId);
      } catch {
        // ignore
      }
    } else {
      try {
        if (e.currentTarget.hasPointerCapture(e.pointerId)) {
          e.currentTarget.releasePointerCapture(e.pointerId);
        }
      } catch {
        // ignore
      }
    }
    const rect = e.currentTarget.getBoundingClientRect();
    const vid = remoteVideoRef.current;
    const c = normalizePointerInViewport(
      e.clientX,
      e.clientY,
      rect,
      vid?.videoWidth ?? 0,
      vid?.videoHeight ?? 0,
    );
    sendHID({
      kind: 'mouse_button',
      display_id: 'display-0',
      x: c.x,
      y: c.y,
      button: browserButtonToProtocol(e.button),
      pressed,
      modifiers: extractModifiers(e, []),
    });
  };

  const handleWheel = (e: React.WheelEvent<HTMLDivElement>) => {
    if (!canControl) return;
    sendHID({
      kind: 'mouse_wheel',
      display_id: 'display-0',
      delta_x: Math.round(e.deltaX),
      delta_y: Math.round(e.deltaY),
    });
  };

  const handleKey = (e: React.KeyboardEvent<HTMLInputElement>, pressed: boolean) => {
    if (!canControl) return;
    const hid = browserKeyToHID(e.code);
    if (!hid) return;
    e.preventDefault();
    sendHID({
      kind: pressed ? 'key_down' : 'key_up',
      hid_code: hid,
      modifiers: extractModifiers(e, []),
    });
  };

  const handleFullscreen = async () => {
    if (!stageRef.current) return;
    if (document.fullscreenElement) {
      await document.exitFullscreen();
    } else {
      await stageRef.current.requestFullscreen();
    }
  };

  const pendingGuests = (hostRoom?.participants ?? []).filter(
    (p) => p.approval_state === 'pending_approval',
  );
  const approvedGuests = (hostRoom?.participants ?? []).filter(
    (p) => p.role !== 'host' && p.approval_state === 'approved',
  );
  const anyControlGranted = approvedGuests.some((p) => p.input_granted);
  const shareUrl = hostRoom ? api.shareURL(hostRoom, tailnetStatus) : '';

  const rttMs =
    rtcSnap.hostStats?.rtt_ms && rtcSnap.hostStats.rtt_ms > 0
      ? Math.round(rtcSnap.hostStats.rtt_ms)
      : rtcSnap.localRttMs !== null
        ? Math.round(rtcSnap.localRttMs)
        : null;

  return (
    <div className="space-y-3">
      {/* Slim Unified Top Action Bar */}
      <div className="flex flex-wrap items-center justify-between gap-2.5 rounded-2xl border border-slate-800 bg-slate-900/80 px-4 py-2.5">
        <div className="flex items-center gap-3">
          {isHost && onBackHome && (
            <button
              type="button"
              onClick={onBackHome}
              aria-label="Back to Home"
              className="rounded-lg border border-slate-800 bg-slate-950 p-1.5 text-slate-400 transition hover:text-white"
            >
              <ArrowLeft className="h-4 w-4" />
            </button>
          )}
          <div>
            <p className="text-sm font-semibold text-white">
              {hostRoom?.title ?? 'Remote Session'}
            </p>
            <p className="text-[11px] text-slate-400">
              {isHost
                ? shareState.active
                  ? `Sharing your screen · ${approvedGuests.length} viewer${approvedGuests.length === 1 ? '' : 's'}`
                  : `Screen paused · ${approvedGuests.length} viewer${approvedGuests.length === 1 ? '' : 's'}`
                : rtcSnap.connectionState === 'connected'
                  ? `Connected${rttMs !== null ? ` · ${rttMs}ms` : ''}${rtcSnap.relayed ? ' (Relay)' : ' (Direct)'}`
                  : `Connecting (${rtcSnap.connectionState})...`}
            </p>
          </div>
        </div>

        {/* Center Share Chip (Host only) */}
        {isHost && hostRoom && (
          <div className="flex flex-wrap items-center gap-2 rounded-xl border border-slate-800 bg-slate-950/90 px-3 py-1.5 text-xs">
            <span className="text-slate-400">PIN</span>
            <span className="font-mono text-sm font-bold tracking-widest text-amber-300">
              {hostRoom.pin}
            </span>
            <span className="text-slate-700">|</span>
            <button
              type="button"
              onClick={() => void handleCopy('link', shareUrl)}
              className="inline-flex items-center gap-1.5 font-medium text-sky-300 transition hover:text-sky-200"
            >
              {copiedKey === 'link' ? (
                <Check className="h-3.5 w-3.5 text-emerald-400" />
              ) : (
                <Copy className="h-3.5 w-3.5" />
              )}
              {copiedKey === 'link' ? 'Copied!' : 'Copy Invite Link'}
            </button>
          </div>
        )}

        {/* Right Controls */}
        <div className="flex flex-wrap items-center gap-1.5">
          {isHost ? (
            <>
              <button
                type="button"
                onClick={() =>
                  shareState.active ? stopHostScreenShare() : void startHostScreenShare()
                }
                className={`inline-flex items-center gap-1.5 rounded-xl px-3 py-1.5 text-xs font-semibold transition ${
                  shareState.active
                    ? 'border border-emerald-500/40 bg-emerald-500/15 text-emerald-200 hover:bg-emerald-500/25'
                    : 'bg-sky-500 text-slate-950 hover:bg-sky-400'
                }`}
              >
                {shareState.active ? (
                  <>
                    <MonitorOff className="h-3.5 w-3.5" />
                    Stop Share
                  </>
                ) : (
                  <>
                    <MonitorUp className="h-3.5 w-3.5" />
                    Share Screen
                  </>
                )}
              </button>

              {anyControlGranted && (
                <button
                  type="button"
                  onClick={() => void handlePanicCut()}
                  className="inline-flex items-center gap-1.5 rounded-xl bg-rose-600 px-3 py-1.5 text-xs font-semibold text-white transition hover:bg-rose-500"
                >
                  <OctagonAlert className="h-3.5 w-3.5" />
                  Stop Control
                </button>
              )}

              <button
                type="button"
                onClick={() => void handleEndSession()}
                className="rounded-xl border border-slate-700 bg-slate-950 px-3 py-1.5 text-xs font-medium text-slate-300 transition hover:border-rose-500/50 hover:text-rose-200"
              >
                End
              </button>
            </>
          ) : (
            <>
              <span
                className={`inline-flex items-center gap-1.5 rounded-xl border px-2.5 py-1.5 text-xs font-medium ${
                  rtcSnap.inputGranted
                    ? 'border-amber-500/40 bg-amber-500/15 text-amber-200'
                    : 'border-slate-700 bg-slate-950 text-slate-300'
                }`}
              >
                {rtcSnap.inputGranted ? (
                  <>
                    <MousePointer2 className="h-3.5 w-3.5" />
                    Control On
                  </>
                ) : (
                  <>
                    <ShieldCheck className="h-3.5 w-3.5 text-emerald-400" />
                    View Only
                  </>
                )}
              </span>
              <button
                type="button"
                onClick={() => setFitMode((m) => (m === 'fit' ? 'native' : 'fit'))}
                className="rounded-xl border border-slate-800 bg-slate-950 px-2.5 py-1.5 text-xs text-slate-300 hover:text-white"
              >
                <Expand className="h-3.5 w-3.5" />
              </button>
              <button
                type="button"
                onClick={() => void handleFullscreen()}
                className="rounded-xl border border-slate-800 bg-slate-950 px-2.5 py-1.5 text-xs text-slate-300 hover:text-white"
              >
                <Maximize2 className="h-3.5 w-3.5" />
              </button>
              {onLeaveViewer && (
                <button
                  type="button"
                  onClick={onLeaveViewer}
                  className="rounded-xl border border-slate-800 bg-slate-950 px-3 py-1.5 text-xs text-slate-300 hover:text-white"
                >
                  Leave
                </button>
              )}
            </>
          )}

          {/* Drawer Toggles */}
          <div className="ml-1 flex items-center gap-1 border-l border-slate-800 pl-2">
            {isHost && (
              <button
                type="button"
                aria-label="People"
                onClick={() => setDrawer((d) => (d === 'people' ? null : 'people'))}
                className={`relative rounded-xl p-1.5 transition ${
                  drawer === 'people'
                    ? 'bg-sky-500/20 text-sky-200'
                    : 'text-slate-400 hover:bg-slate-800 hover:text-white'
                }`}
              >
                <Users className="h-4 w-4" />
                {approvedGuests.length > 0 && (
                  <span className="absolute -top-1 -right-1 flex h-4 w-4 items-center justify-center rounded-full bg-sky-500 text-[10px] font-bold text-slate-950">
                    {approvedGuests.length}
                  </span>
                )}
              </button>
            )}
            <button
              type="button"
              aria-label="Chat"
              onClick={() => setDrawer((d) => (d === 'chat' ? null : 'chat'))}
              className={`rounded-xl p-1.5 transition ${
                drawer === 'chat'
                  ? 'bg-sky-500/20 text-sky-200'
                  : 'text-slate-400 hover:bg-slate-800 hover:text-white'
              }`}
            >
              <MessageSquare className="h-4 w-4" />
            </button>
            {isHost && (
              <>
                <button
                  type="button"
                  aria-label="Files"
                  onClick={() => setDrawer((d) => (d === 'files' ? null : 'files'))}
                  className={`rounded-xl p-1.5 transition ${
                    drawer === 'files'
                      ? 'bg-sky-500/20 text-sky-200'
                      : 'text-slate-400 hover:bg-slate-800 hover:text-white'
                  }`}
                >
                  <FolderSync className="h-4 w-4" />
                </button>
                <button
                  type="button"
                  aria-label="Clipboard"
                  onClick={() => setDrawer((d) => (d === 'clipboard' ? null : 'clipboard'))}
                  className={`rounded-xl p-1.5 transition ${
                    drawer === 'clipboard'
                      ? 'bg-sky-500/20 text-sky-200'
                      : 'text-slate-400 hover:bg-slate-800 hover:text-white'
                  }`}
                >
                  <ClipboardCheck className="h-4 w-4" />
                </button>
              </>
            )}
          </div>
        </div>
      </div>

      {/* Inline Knock / Approval Banner (Host only) */}
      {isHost && pendingGuests.length > 0 && (
        <div className="space-y-2">
          {pendingGuests.map((guest) => (
            <div
              key={guest.id}
              className="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-amber-500/40 bg-amber-500/10 px-4 py-3 text-sm"
            >
              <div className="flex items-center gap-2.5">
                <span className="h-2.5 w-2.5 animate-pulse rounded-full bg-amber-400" />
                <span className="font-medium text-white">{guest.display_name}</span>
                <span className="text-xs text-amber-200/80">wants to join this session</span>
              </div>
              <div className="flex items-center gap-2">
                <button
                  type="button"
                  disabled={busyId === guest.id}
                  onClick={() => void handleApprove(guest.id, false)}
                  className="inline-flex items-center gap-1.5 rounded-xl bg-emerald-500 px-3 py-1.5 text-xs font-semibold text-slate-950 hover:bg-emerald-400"
                >
                  <UserCheck className="h-3.5 w-3.5" />
                  Allow View
                </button>
                <button
                  type="button"
                  disabled={busyId === guest.id}
                  onClick={() => void handleApprove(guest.id, true)}
                  className="inline-flex items-center gap-1.5 rounded-xl border border-sky-400/50 bg-sky-500/15 px-3 py-1.5 text-xs font-semibold text-sky-200 hover:bg-sky-500/25"
                >
                  <MousePointer2 className="h-3.5 w-3.5" />
                  Allow Control
                </button>
                <button
                  type="button"
                  disabled={busyId === guest.id}
                  onClick={() => void handleRevoke(guest.id)}
                  className="inline-flex items-center gap-1 rounded-xl border border-rose-500/40 bg-rose-500/10 px-3 py-1.5 text-xs font-medium text-rose-200 hover:bg-rose-500/20"
                >
                  <UserX className="h-3.5 w-3.5" />
                  Deny
                </button>
              </div>
            </div>
          ))}
        </div>
      )}

      {(notice || shareState.error || rtcSnap.error || rtcSnap.lastControlNotice) && (
        <div className="flex items-center justify-between rounded-xl border border-slate-800 bg-slate-900/90 px-4 py-2 text-xs text-slate-200">
          <span>{shareState.error ?? rtcSnap.error ?? notice ?? rtcSnap.lastControlNotice}</span>
          <button
            type="button"
            onClick={() => setNotice(null)}
            className="text-slate-400 hover:text-white"
          >
            <X className="h-3.5 w-3.5" />
          </button>
        </div>
      )}

      {/* Main Stage + Optional Collapsible Right Drawer */}
      <div className="flex flex-col gap-3 lg:flex-row">
        {isHost ? (
          <div
            ref={stageRef}
            className="relative flex min-h-[62vh] flex-1 select-none items-center justify-center overflow-hidden rounded-2xl border border-slate-800 bg-slate-950"
          >
            <video
              ref={hostVideoRef}
              autoPlay
              muted
              playsInline
              className={`h-full max-h-[75vh] w-full object-contain transition-opacity ${
                hostPreviewStream ? 'opacity-100' : 'pointer-events-none opacity-0'
              }`}
            />
            {!hostPreviewStream && (
              <div className="absolute inset-0 flex flex-col items-center justify-center p-6 text-center">
                <div className="flex h-14 w-14 items-center justify-center rounded-2xl border border-slate-800 bg-slate-900">
                  <MonitorUp className="h-7 w-7 text-sky-400" />
                </div>
                <h3 className="mt-4 text-base font-semibold text-white">
                  Choose a screen or window to share
                </h3>
                <p className="mt-1 max-w-sm text-xs text-slate-400">
                  Uses your OS native screen picker (Wayland, macOS, or Windows) with low CPU
                  encoding.
                </p>
                <button
                  type="button"
                  onClick={() => void startHostScreenShare()}
                  className="mt-5 inline-flex items-center gap-2 rounded-2xl bg-sky-500 px-5 py-2.5 text-sm font-semibold text-slate-950 transition hover:bg-sky-400"
                >
                  <MonitorUp className="h-4 w-4" />
                  Share Screen
                </button>
              </div>
            )}
          </div>
        ) : (
          <div
            ref={stageRef}
            role="application"
            aria-label="Remote screen"
            onPointerMove={handlePointerMove}
            onPointerDown={(e) => handlePointerButton(e, true)}
            onPointerUp={(e) => handlePointerButton(e, false)}
            onPointerCancel={() => {
              if (canControl) sendHID({ kind: 'release_all' });
            }}
            onContextMenu={(e) => e.preventDefault()}
            onWheel={handleWheel}
            className="relative flex min-h-[62vh] flex-1 select-none items-center justify-center overflow-hidden rounded-2xl border border-slate-800 bg-slate-950"
          >
            <input
              ref={keyTrapRef}
              type="text"
              readOnly
              aria-label="Remote keyboard input"
              onKeyDown={(e) => handleKey(e, true)}
              onKeyUp={(e) => handleKey(e, false)}
              className="sr-only"
            />
            <video
              ref={remoteVideoRef}
              autoPlay
              playsInline
              muted
              onLoadedMetadata={(e) => {
                const vid = e.currentTarget;
                if (vid.videoWidth > 0) setRemoteVideoReady(true);
                void vid.play().catch(() => {});
              }}
              onCanPlay={(e) => {
                const vid = e.currentTarget;
                if (vid.videoWidth > 0) setRemoteVideoReady(true);
                void vid.play().catch(() => {});
              }}
              onResize={(e) => {
                if (e.currentTarget.videoWidth > 0) setRemoteVideoReady(true);
              }}
              className={`h-full max-h-[78vh] w-full transition-opacity ${
                fitMode === 'fit' ? 'object-contain' : 'object-none'
              } ${remoteVideoReady ? 'opacity-100' : 'opacity-0'}`}
            />
            {!remoteVideoReady && (
              <div className="pointer-events-none absolute inset-0 flex flex-col items-center justify-center p-6 text-center">
                <div className="h-9 w-9 animate-spin rounded-full border-2 border-slate-700 border-t-sky-400" />
                <p className="mt-4 text-sm font-medium text-slate-200">
                  {rtcSnap.connectionState === 'connected'
                    ? 'Connected — waiting for host to share their screen...'
                    : 'Connecting directly via WebRTC...'}
                </p>
                <p className="mt-1 text-xs text-slate-500">
                  Video starts automatically the moment the host picks a display.
                </p>
              </div>
            )}
          </div>
        )}

        {/* Clean Collapsible Right Sidebar */}
        {drawer && (
          <aside className="flex w-full shrink-0 flex-col rounded-2xl border border-slate-800 bg-slate-900/80 lg:w-80">
            <div className="flex items-center justify-between border-b border-slate-800 px-4 py-3">
              <h3 className="text-xs font-semibold uppercase tracking-wider text-slate-300">
                {drawer}
              </h3>
              <button
                type="button"
                onClick={() => setDrawer(null)}
                className="text-slate-400 hover:text-white"
              >
                <X className="h-4 w-4" />
              </button>
            </div>

            {drawer === 'people' && isHost && (
              <div className="flex-1 space-y-2.5 overflow-y-auto p-4">
                {approvedGuests.length === 0 ? (
                  <p className="text-xs text-slate-400">
                    Share the link and PIN above to invite up to 5 viewers.
                  </p>
                ) : (
                  approvedGuests.map((p) => (
                    <div
                      key={p.id}
                      className="space-y-2 rounded-xl border border-slate-800 bg-slate-950/70 p-3 text-xs"
                    >
                      <div className="flex items-center justify-between">
                        <span className="font-medium text-white">{p.display_name}</span>
                        <button
                          type="button"
                          onClick={() => void handleRevoke(p.id)}
                          className="text-rose-400 hover:text-rose-300"
                        >
                          Remove
                        </button>
                      </div>
                      <button
                        type="button"
                        disabled={busyId === p.id}
                        onClick={() => void handleToggleControl(p.id, !p.input_granted)}
                        className={`w-full rounded-lg border px-2.5 py-1.5 font-medium transition ${
                          p.input_granted
                            ? 'border-amber-500/40 bg-amber-500/15 text-amber-200'
                            : 'border-slate-700 bg-slate-900 text-slate-300 hover:text-white'
                        }`}
                      >
                        {p.input_granted ? 'Control Enabled (Click to Revoke)' : 'Grant Control'}
                      </button>
                    </div>
                  ))
                )}
              </div>
            )}

            {drawer === 'chat' && (
              <>
                <div className="flex-1 space-y-2 overflow-y-auto p-4">
                  {messages.length === 0 ? (
                    <p className="text-xs text-slate-500">No messages yet.</p>
                  ) : (
                    messages.map((m) => (
                      <div
                        key={m.message_id}
                        className="rounded-xl border border-slate-800 bg-slate-950/70 p-2.5 text-xs"
                      >
                        <p className="font-semibold text-sky-300">{m.sender_name}</p>
                        <p className="mt-0.5 whitespace-pre-wrap text-slate-200">{m.body}</p>
                      </div>
                    ))
                  )}
                </div>
                <form
                  onSubmit={(e) => void handleSendChat(e)}
                  className="flex gap-1.5 border-t border-slate-800 p-3"
                >
                  <input
                    type="text"
                    value={chatDraft}
                    onChange={(e) => setChatDraft(e.target.value)}
                    placeholder="Message..."
                    className="flex-1 rounded-xl border border-slate-700 bg-slate-950 px-3 py-1.5 text-xs text-white focus:border-sky-500 focus:outline-none"
                  />
                  <button
                    type="submit"
                    aria-label="Send message"
                    className="rounded-xl bg-sky-500 p-2 text-slate-950 hover:bg-sky-400"
                  >
                    <Send className="h-3.5 w-3.5" />
                  </button>
                </form>
              </>
            )}

            {drawer === 'files' && isHost && (
              <div className="flex-1 space-y-3 overflow-y-auto p-4">
                <input
                  ref={fileInputRef}
                  type="file"
                  multiple
                  className="hidden"
                  onChange={(e) => {
                    void handleFileUpload(e.target.files);
                    e.target.value = '';
                  }}
                />
                <button
                  type="button"
                  onClick={() => fileInputRef.current?.click()}
                  className="flex w-full items-center justify-center gap-2 rounded-xl border border-dashed border-slate-700 bg-slate-950/60 py-4 text-xs font-medium text-sky-300 hover:border-sky-500/50"
                >
                  <FileUp className="h-4 w-4" />
                  Upload File (SHA-256)
                </button>
                <div className="space-y-2">
                  {transfers.map((tr) => (
                    <div
                      key={tr.id}
                      className="flex items-center justify-between gap-2 rounded-xl border border-slate-800 bg-slate-950/70 px-3 py-2 text-xs"
                    >
                      <span className="truncate font-mono text-slate-200">{tr.safe_file_name}</span>
                      {tr.status === 'completed' ? (
                        <a
                          href={api.downloadTransferURL(tr.id)}
                          download={tr.safe_file_name}
                          className="shrink-0 text-sky-300 hover:text-sky-200"
                        >
                          <Download className="h-3.5 w-3.5" />
                        </a>
                      ) : (
                        <span className="text-[11px] text-slate-500">{tr.status}</span>
                      )}
                    </div>
                  ))}
                </div>
              </div>
            )}

            {drawer === 'clipboard' && isHost && (
              <form
                onSubmit={(e) => void handleSyncClipboard(e)}
                className="flex flex-1 flex-col gap-2.5 p-4"
              >
                <textarea
                  rows={5}
                  value={clipboardText}
                  onChange={(e) => setClipboardText(e.target.value)}
                  placeholder="Paste text to share across viewers..."
                  className="w-full rounded-xl border border-slate-700 bg-slate-950 p-2.5 text-xs text-white focus:border-sky-500 focus:outline-none"
                />
                <button
                  type="submit"
                  className="rounded-xl bg-emerald-500 py-2 text-xs font-semibold text-slate-950 hover:bg-emerald-400"
                >
                  Sync Clipboard
                </button>
                {clipboardMsg && <p className="text-xs text-slate-300">{clipboardMsg}</p>}
              </form>
            )}
          </aside>
        )}
      </div>
    </div>
  );
}
