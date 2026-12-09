import type {
  ChatMessage,
  ClipboardEvent,
  HealthResponse,
  InputEvent,
  Room,
  RoomStatsResponse,
  SignalEnvelope,
  TailnetStatusResponse,
  TransferRecord,
} from '@tailassist/protocol';
import {
  Activity,
  ArrowLeft,
  Check,
  ClipboardCheck,
  ClipboardPaste,
  Copy,
  Download,
  Expand,
  FileUp,
  FolderSync,
  Keyboard,
  Maximize2,
  MessageSquare,
  Mic,
  MicOff,
  Monitor,
  MonitorOff,
  MonitorUp,
  MousePointer2,
  OctagonAlert,
  QrCode,
  Send,
  ShieldCheck,
  UserCheck,
  Users,
  UserX,
  Video,
  Volume2,
  VolumeX,
  X,
} from 'lucide-react';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { NativeCapturePanel } from '../../components/capture/NativeCapturePanel';
import { StatsHud } from '../../components/hud/StatsHud';
import { LanguageSwitcher } from '../../components/LanguageSwitcher';
import { MeetAudioRenderer, MeetStatusPanel } from '../../components/meet/MeetStatusPanel';
import { RemoteTouchLayer } from '../../components/touch/RemoteTouchLayer';
import { ApiError, api } from '../../lib/api';
import {
  browserButtonToProtocol,
  browserKeyToHID,
  extractModifiers,
  normalizePointerInViewport,
} from '../../lib/hid';
import { useI18n } from '../../lib/i18n';
import { generateQRMatrix, qrMatrixToSVG } from '../../lib/qrcode';
import {
  HOST_MEET_PEER_ID,
  type HostScreenShareState,
  INITIAL_MEET_LOCAL,
  type MeetLocalState,
  type MeetPeerStream,
  TailAssistHostSharer,
  TailAssistWebRTC,
  type WebRTCSessionSnapshot,
} from '../../lib/webrtc';

type DrawerTab = 'people' | 'chat' | 'files' | 'clipboard' | 'capture' | 'meet' | null;

interface SessionWorkspaceProps {
  /** Host mode: live Room from Host state */
  hostRoom?: Room | null;
  hostHealth?: HealthResponse | null;
  hostSignal?: { seq: number; env: SignalEnvelope } | null;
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
  inputSentCount: 0,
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
const STICKY_MODIFIERS = [
  { id: 'ctrl', label: 'Ctrl', hid: 224 },
  { id: 'alt', label: 'Alt', hid: 226 },
  { id: 'meta', label: 'Super', hid: 227 },
  { id: 'shift', label: 'Shift', hid: 225 },
] as const;

function encodeUTF8Base64(text: string): string {
  const bytes = new TextEncoder().encode(text);
  let binary = '';
  for (const b of bytes) binary += String.fromCharCode(b);
  return btoa(binary);
}

function decodeUTF8Base64(b64: string): string {
  try {
    const binary = atob(b64);
    const bytes = Uint8Array.from(binary, (c) => c.charCodeAt(0));
    return new TextDecoder().decode(bytes);
  } catch {
    return '';
  }
}

function formatSize(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

function formatTime(iso?: string): string {
  if (!iso) return '';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '';
  return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
}

async function computeSHA256(file: File): Promise<string | undefined> {
  if (!window.crypto?.subtle) return undefined;
  const buf = await file.arrayBuffer();
  const digest = await window.crypto.subtle.digest('SHA-256', buf);
  return Array.from(new Uint8Array(digest))
    .map((b) => b.toString(16).padStart(2, '0'))
    .join('');
}

function upsertTransfer(list: TransferRecord[], item: TransferRecord): TransferRecord[] {
  const idx = list.findIndex((t) => t.id === item.id);
  if (idx === -1) return [item, ...list];
  const next = [...list];
  next[idx] = item;
  return next;
}

function upsertChat(list: ChatMessage[], msg: ChatMessage): ChatMessage[] {
  if (list.some((m) => m.message_id === msg.message_id)) return list;
  return [...list, msg];
}

function upsertClipboard(list: ClipboardEvent[], ev: ClipboardEvent): ClipboardEvent[] {
  if (list.some((c) => c.event_id === ev.event_id)) return list;
  return [ev, ...list].slice(0, 15);
}

export function SessionWorkspace({
  hostRoom = null,
  hostHealth = null,
  hostSignal = null,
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
  // Subscribes the whole session subtree to locale changes.
  const { t } = useI18n();

  const [drawer, setDrawer] = useState<DrawerTab>(null);
  const drawerRef = useRef<DrawerTab>(null);
  drawerRef.current = drawer;

  const [unreadChat, setUnreadChat] = useState(0);
  const [unreadFiles, setUnreadFiles] = useState(0);
  const [unreadClipboard, setUnreadClipboard] = useState(0);
  const [copiedKey, setCopiedKey] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [busyId, setBusyId] = useState<string | null>(null);
  const [qrOpen, setQrOpen] = useState(false);
  const [qrMode, setQrMode] = useState<'dns' | 'ip'>('dns');
  const [dragOver, setDragOver] = useState(false);

  // Host native browser screen share state (getDisplayMedia -> p_host_share -> Pion zero-copy RTP)
  const [shareState, setShareState] = useState<HostScreenShareState>({
    active: false,
    connecting: false,
    connectionState: 'idle',
    error: null,
  });
  const [hostPreviewStream, setHostPreviewStream] = useState<MediaStream | null>(null);
  const [roomStats, setRoomStats] = useState<RoomStatsResponse | null>(null);
  const sharerRef = useRef<TailAssistHostSharer | null>(null);
  const hostVideoRef = useRef<HTMLVideoElement | null>(null);

  // Viewer WebRTC + remote control ergonomics state
  const [rtcSnap, setRtcSnap] = useState<WebRTCSessionSnapshot>(INITIAL_RTC);
  const [remoteVideoReady, setRemoteVideoReady] = useState(false);
  const [audioMuted, setAudioMuted] = useState(true);
  const [fitMode, setFitMode] = useState<'fit' | 'native'>('fit');
  const [hudVisible, setHudVisible] = useState(false);
  const [clipboardSensitive, setClipboardSensitive] = useState(false);
  const [stickyMods, setStickyMods] = useState<string[]>([]);
  const [typeTextOpen, setTypeTextOpen] = useState(false);
  const [typeTextDraft, setTypeTextDraft] = useState('');
  const rtcRef = useRef<TailAssistWebRTC | null>(null);
  const remoteVideoRef = useRef<HTMLVideoElement | null>(null);
  const stageRef = useRef<HTMLDivElement | null>(null);
  const keyTrapRef = useRef<HTMLInputElement | null>(null);
  const lastMoveRef = useRef(0);

  // Shared session tools: Meet Voice/Video, Chat, Files, Clipboard
  const [meetLocal, setMeetLocal] = useState<MeetLocalState>(INITIAL_MEET_LOCAL);
  const [meetPeers, setMeetPeers] = useState<MeetPeerStream[]>([]);
  const hostMeetRef = useRef<TailAssistWebRTC | null>(null);
  const [messages, setMessages] = useState<ChatMessage[]>([]);
  const [chatDraft, setChatDraft] = useState('');
  const [chatSending, setChatSending] = useState(false);
  const [transfers, setTransfers] = useState<TransferRecord[]>([]);
  const [uploadingName, setUploadingName] = useState<string | null>(null);
  const [clipboardText, setClipboardText] = useState('');
  const [clipboardFeed, setClipboardFeed] = useState<ClipboardEvent[]>([]);
  const [clipboardMsg, setClipboardMsg] = useState<string | null>(null);
  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const chatEndRef = useRef<HTMLDivElement | null>(null);
  const pendingViewerFilesRef = useRef<Map<string, File>>(new Map());
  const activeUploadsRef = useRef<Set<string>>(new Set());

  const openDrawer = (tab: DrawerTab) => {
    setDrawer((curr) => {
      const next = curr === tab ? null : tab;
      if (next === 'chat') setUnreadChat(0);
      if (next === 'files') setUnreadFiles(0);
      if (next === 'clipboard') setUnreadClipboard(0);
      return next;
    });
  };

  // Auto-scroll chat to newest message whenever drawer is open or messages arrive.
  useEffect(() => {
    if (drawer === 'chat' && messages.length > 0) {
      chatEndRef.current?.scrollIntoView({ behavior: 'smooth', block: 'end' });
    }
  }, [drawer, messages.length]);

  // Close QR modal cleanly on Escape key.
  useEffect(() => {
    if (!qrOpen) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setQrOpen(false);
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [qrOpen]);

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

  // Sync audioMuted toggle onto the viewer <video> element.
  useEffect(() => {
    const el = remoteVideoRef.current;
    if (!el) return;
    el.muted = audioMuted;
    if (!audioMuted && el.paused) {
      void el.play().catch(() => {});
    }
  }, [audioMuted]);

  // Primitive viewer identifiers so parent re-renders NEVER tear down WebRTC.
  const viewerRoomId = viewerSession?.roomId ?? '';
  const viewerParticipantId = viewerSession?.participantId ?? '';
  const viewerToken = viewerSession?.token ?? '';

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
              break;
            }
          }
        }
        setNotice(`Sent "${tr.safe_file_name}" (SHA-256 verified).`);
      } catch (err) {
        setNotice(err instanceof Error ? err.message : 'File upload failed');
      } finally {
        activeUploadsRef.current.delete(tr.id);
        setUploadingName(null);
      }
    },
    [viewerRoomId, viewerParticipantId, viewerToken],
  );

  // Host Meet-only WebRTC peer (p_host_meet) so Host can hear/see viewers and
  // join bidirectional voice/video without colliding with p_host or p_host_share.
  const hostRoomId = hostRoom?.id ?? '';
  const hostRoomToken = hostRoom?.token ?? '';
  useEffect(() => {
    if (!isHost || !hostRoomId || !hostRoomToken) return;
    const meetClient = new TailAssistWebRTC({
      roomId: hostRoomId,
      participantId: HOST_MEET_PEER_ID,
      token: hostRoomToken,
      recvScreen: false,
      onSnapshot: () => {},
      onMeetStreams: setMeetPeers,
      onMeetLocalChange: setMeetLocal,
    });
    hostMeetRef.current = meetClient;
    meetClient.connect();
    return () => {
      meetClient.disconnect();
      hostMeetRef.current = null;
      setMeetPeers([]);
      setMeetLocal(INITIAL_MEET_LOCAL);
    };
  }, [isHost, hostRoomId, hostRoomToken]);

  const handleToggleMeetMic = () => {
    const target = isHost ? hostMeetRef.current : rtcRef.current;
    void target?.toggleMeetMic();
  };

  const handleToggleMeetCam = () => {
    const target = isHost ? hostMeetRef.current : rtcRef.current;
    void target?.toggleMeetCam();
  };

  const handleLeaveMeet = () => {
    const target = isHost ? hostMeetRef.current : rtcRef.current;
    void target?.leaveMeetMedia();
  };

  // Viewer WebRTC + initial HTTP history sync (Chat, Files, Clipboard)
  useEffect(() => {
    if (!viewerRoomId || !viewerParticipantId || !viewerToken) return;
    setRemoteVideoReady(false);
    const auth = { participantId: viewerParticipantId, token: viewerToken };

    // Hydrate existing room chat, files, and clipboard immediately via room-scoped REST.
    void Promise.all([
      api
        .getRoomChat(viewerRoomId, auth)
        .then((res) => setMessages(res.messages ?? []))
        .catch(() => {}),
      api
        .listRoomTransfers(viewerRoomId, viewerParticipantId, viewerToken)
        .then((res) => setTransfers(res.transfers ?? []))
        .catch(() => {}),
      api
        .getRoomClipboard(viewerRoomId, auth)
        .then((res) => setClipboardFeed(res.recent_events ?? []))
        .catch(() => {}),
    ]);

    const client = new TailAssistWebRTC({
      roomId: viewerRoomId,
      participantId: viewerParticipantId,
      token: viewerToken,
      onSnapshot: setRtcSnap,
      onMeetStreams: setMeetPeers,
      onMeetLocalChange: setMeetLocal,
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
        setMessages((prev) => {
          if (prev.some((m) => m.message_id === msg.message_id)) return prev;
          if (drawerRef.current !== 'chat' && msg.sender_id !== viewerParticipantId) {
            setUnreadChat((n) => n + 1);
          }
          return [...prev, msg];
        });
      },
      onClipboardEvent: (ev) => {
        setClipboardFeed((prev) => {
          if (prev.some((c) => c.event_id === ev.event_id)) return prev;
          if (drawerRef.current !== 'clipboard' && ev.origin_peer_id !== viewerParticipantId) {
            setUnreadClipboard((n) => n + 1);
          }
          return [ev, ...prev].slice(0, 15);
        });
      },
      onFileTransfer: (tr) => {
        setTransfers((prev) => upsertTransfer(prev, tr));
        if (
          drawerRef.current !== 'files' &&
          tr.sender_peer_id !== viewerParticipantId &&
          (tr.status === 'completed' || tr.status === 'offered')
        ) {
          setUnreadFiles((n) => n + 1);
        }
        if (tr.status === 'approved' && pendingViewerFilesRef.current.has(tr.id)) {
          void streamViewerApprovedFile(tr);
        }
      },
    });
    rtcRef.current = client;
    client.connect();
    return () => {
      client.disconnect();
      rtcRef.current = null;
    };
  }, [viewerRoomId, viewerParticipantId, viewerToken, streamViewerApprovedFile]);

  // Release held remote inputs whenever viewer tab loses focus.
  useEffect(() => {
    if (isHost) return;
    const onBlur = () => {
      if (rtcRef.current && rtcSnap.inputGranted) {
        setStickyMods([]);
        rtcRef.current.sendInput({ kind: 'release_all' });
      }
    };
    window.addEventListener('blur', onBlur);
    return () => window.removeEventListener('blur', onBlur);
  }, [isHost, rtcSnap.inputGranted]);

  // Host instant WebSocket push handler (from App's p_host SignalingSocket).
  useEffect(() => {
    if (!isHost || !hostSignal || !activeRoomId) return;
    const { env } = hostSignal;
    if (env.room_id !== activeRoomId) return;

    if (env.type === 'chat_message') {
      const msg = env.payload as ChatMessage | undefined;
      if (msg?.message_id) {
        setMessages((prev) => {
          if (prev.some((m) => m.message_id === msg.message_id)) return prev;
          if (drawerRef.current !== 'chat' && msg.sender_id !== 'p_host') {
            setUnreadChat((n) => n + 1);
          }
          return [...prev, msg];
        });
      }
    } else if (env.type === 'transfer_update') {
      const tr = env.payload as TransferRecord | undefined;
      if (tr?.id) {
        setTransfers((prev) => upsertTransfer(prev, tr));
        if (
          drawerRef.current !== 'files' &&
          tr.sender_peer_id !== 'p_host' &&
          (tr.status === 'offered' || tr.status === 'completed')
        ) {
          setUnreadFiles((n) => n + 1);
        }
      }
    } else if (env.type === 'clipboard_event') {
      const ev = env.payload as ClipboardEvent | undefined;
      if (ev?.event_id) {
        setClipboardFeed((prev) => {
          if (prev.some((c) => c.event_id === ev.event_id)) return prev;
          if (drawerRef.current !== 'clipboard' && ev.origin_peer_id !== 'p_host') {
            setUnreadClipboard((n) => n + 1);
          }
          return [ev, ...prev].slice(0, 15);
        });
      }
    }
  }, [isHost, hostSignal, activeRoomId]);

  // Host initial hydration + slow safety resync (15s) & live input stats refresh when People drawer is open.
  useEffect(() => {
    if (!isHost || !activeRoomId) return;
    const syncHostTools = async () => {
      try {
        const [chatRes, fileRes, cbRes, statsRes] = await Promise.all([
          api.getRoomChat(activeRoomId),
          api.listTransfers(activeRoomId),
          api.getClipboardStatus(),
          api.getRoomStats(activeRoomId),
        ]);
        setMessages(chatRes.messages ?? []);
        setTransfers(fileRes.transfers ?? []);
        setClipboardFeed(cbRes.recent_events ?? []);
        setRoomStats(statsRes);
      } catch {
        // ignore transient fetch failure
      }
    };
    void syncHostTools();
    const timer = window.setInterval(() => void syncHostTools(), 8000);
    return () => window.clearInterval(timer);
  }, [isHost, activeRoomId]);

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

  const handlePanicCut = useCallback(async () => {
    try {
      await api.panicRevoke();
      await onRoomsChanged?.();
      setNotice('All remote input control immediately revoked.');
    } catch (err) {
      setNotice(err instanceof Error ? err.message : 'Panic cut failed');
    }
  }, [onRoomsChanged]);

  // Global host panic-cut shortcut: Ctrl+Alt+Shift+Backspace revokes all remote HID grants immediately.
  useEffect(() => {
    if (!isHost) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.ctrlKey && event.altKey && event.shiftKey && event.key === 'Backspace') {
        event.preventDefault();
        void handlePanicCut();
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [isHost, handlePanicCut]);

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

  // Reliable bidirectional Chat submit (canonical REST -> instant WS + DataChannel fanout)
  const handleSendChat = async (e: React.FormEvent) => {
    e.preventDefault();
    const trimmed = chatDraft.trim();
    if (!trimmed || !activeRoomId || chatSending) return;
    setChatSending(true);
    try {
      if (isHost && hostRoom) {
        const sent = await api.sendRoomChat(hostRoom.id, {
          sender_id: 'p_host',
          sender_name: `${hostRoom.host_name} (Host)`,
          body: trimmed,
        });
        setMessages((prev) => upsertChat(prev, sent));
        setChatDraft('');
      } else if (viewerRoomId && viewerParticipantId && viewerToken) {
        const sent = await api.sendRoomChat(
          viewerRoomId,
          { body: trimmed },
          { participantId: viewerParticipantId, token: viewerToken },
        );
        setMessages((prev) => upsertChat(prev, sent));
        setChatDraft('');
      }
    } catch (err) {
      setNotice(err instanceof Error ? err.message : 'Unable to send message');
    } finally {
      setChatSending(false);
    }
  };

  // Room-scoped resumable File Upload (Host & Viewer, click or drag-and-drop!)
  const handleFileUpload = async (fileList: FileList | File[] | null) => {
    if (!fileList || fileList.length === 0 || !activeRoomId) return;
    const filesArr = Array.from(fileList);

    for (const file of filesArr) {
      setUploadingName(file.name);
      try {
        const hash = await computeSHA256(file);
        if (isHost && hostRoom) {
          const created = await api.createTransfer({
            room_id: hostRoom.id,
            sender_peer_id: 'p_host',
            sender_name: `${hostRoom.host_name} (Host)`,
            file_name: file.name,
            size_bytes: file.size,
            mime_type: file.type || 'application/octet-stream',
            expected_sha256: hash,
          });
          setTransfers((prev) => upsertTransfer(prev, created));
          await api.approveTransfer(created.id);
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
            },
          );
          pendingViewerFilesRef.current.set(offered.id, file);
          setTransfers((prev) => upsertTransfer(prev, offered));
          setNotice(`Offered "${offered.safe_file_name}" — waiting for host to accept.`);
        }
      } catch (err) {
        setNotice(err instanceof Error ? err.message : 'File upload failed');
      } finally {
        setUploadingName(null);
      }
    }
  };

  const handleHostTransferDecision = async (transferId: string, accept: boolean) => {
    try {
      const updated = accept
        ? await api.approveTransfer(transferId)
        : await api.rejectTransfer(transferId);
      setTransfers((prev) => upsertTransfer(prev, updated));
    } catch (err) {
      setNotice(err instanceof Error ? err.message : 'Unable to update transfer');
    }
  };

  const handleCancelTransfer = async (transferId: string) => {
    try {
      const updated = isHost
        ? await api.cancelTransfer(transferId)
        : await api.cancelRoomTransfer(viewerRoomId, transferId, viewerParticipantId, viewerToken);
      pendingViewerFilesRef.current.delete(transferId);
      setTransfers((prev) => upsertTransfer(prev, updated));
    } catch (err) {
      setNotice(err instanceof Error ? err.message : 'Unable to cancel transfer');
    }
  };

  // Drag-and-drop handlers for Stage & Files drawer
  const handleStageDragOver = (e: React.DragEvent) => {
    if (e.dataTransfer.types.includes('Files')) {
      e.preventDefault();
      e.dataTransfer.dropEffect = 'copy';
      setDragOver(true);
    }
  };

  const handleStageDragLeave = (e: React.DragEvent) => {
    if (e.currentTarget === e.target) {
      setDragOver(false);
    }
  };

  const handleStageDrop = (e: React.DragEvent) => {
    e.preventDefault();
    setDragOver(false);
    if (e.dataTransfer.files && e.dataTransfer.files.length > 0) {
      setDrawer('files');
      setUnreadFiles(0);
      void handleFileUpload(e.dataTransfer.files);
    }
  };

  // Reliable bidirectional Clipboard Sync (writes to Host OS clipboard + WS/DataChannel broadcast)
  const syncClipboardPayload = async (rawText: string) => {
    if (!rawText.trim() || !activeRoomId) return;
    try {
      const payload = {
        room_id: activeRoomId,
        origin_peer_id: isHost ? 'p_host' : viewerParticipantId,
        mime_type: 'text/plain',
        content_base64: encodeUTF8Base64(rawText),
        // Marked entries are dropped by the host LoopGuard and never leave this machine.
        sensitive: clipboardSensitive,
      };
      const resp = isHost
        ? await api.syncClipboard(payload)
        : await api.syncRoomClipboard(activeRoomId, payload, {
            participantId: viewerParticipantId,
            token: viewerToken,
          });
      if (resp.applied) {
        setClipboardMsg(
          isHost ? 'Synced to room viewers' : 'Synced to host OS clipboard (ready for Ctrl+V)',
        );
        setClipboardText('');
        // Optimistically update local feed if WS hasn't echoed yet.
        setClipboardFeed((prev) =>
          upsertClipboard(prev, {
            event_id: `cb_local_${resp.sha256 ?? Date.now()}`,
            origin_peer_id: isHost ? 'p_host' : viewerParticipantId,
            mime_type: 'text/plain',
            content_base64: payload.content_base64,
            byte_size: rawText.length,
            sha256: resp.sha256 ?? '',
            sensitive: false,
            sent_at: new Date().toISOString(),
          }),
        );
      } else {
        setClipboardMsg(`Skipped (${resp.reason ?? 'unchanged'})`);
      }
    } catch (err) {
      if (err instanceof ApiError && err.status === 422) {
        setClipboardMsg('Blocked sensitive content');
      } else {
        setClipboardMsg(err instanceof Error ? err.message : 'Sync failed');
      }
    }
  };

  const handleSyncClipboard = async (e: React.FormEvent) => {
    e.preventDefault();
    await syncClipboardPayload(clipboardText);
  };

  const handleGrabAndSyncClipboard = async () => {
    try {
      const txt = await navigator.clipboard.readText();
      if (!txt) {
        setClipboardMsg('Your clipboard is empty.');
        return;
      }
      await syncClipboardPayload(txt);
    } catch {
      setClipboardMsg('Browser blocked clipboard read — paste into the box below instead.');
    }
  };

  // Viewer HID handlers (only active when host explicitly granted control)
  const canControl = !isHost && rtcSnap.connectionState === 'connected' && rtcSnap.inputGranted;

  const sendHID = (ev: InputEvent) => {
    if (!canControl || !rtcRef.current) return;
    rtcRef.current.sendInput(ev);
  };

  const pointerCoordsFromEvent = (e: React.PointerEvent<HTMLDivElement>) => {
    const vid = remoteVideoRef.current;
    const rect = (vid ?? e.currentTarget).getBoundingClientRect();
    return normalizePointerInViewport(
      e.clientX,
      e.clientY,
      rect,
      fitMode === 'fit' ? (vid?.videoWidth ?? 0) : 0,
      fitMode === 'fit' ? (vid?.videoHeight ?? 0) : 0,
    );
  };

  const handlePointerMove = (e: React.PointerEvent<HTMLDivElement>) => {
    if (!canControl) return;
    const now = performance.now();
    if (now - lastMoveRef.current < 16) return;
    lastMoveRef.current = now;
    const c = pointerCoordsFromEvent(e);
    sendHID({ kind: 'mouse_move', display_id: 'display-0', x: c.x, y: c.y });
  };

  const handlePointerButton = (e: React.PointerEvent<HTMLDivElement>, pressed: boolean) => {
    if (!canControl) return;
    if (pressed) {
      keyTrapRef.current?.focus({ preventScroll: true });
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
    const c = pointerCoordsFromEvent(e);
    sendHID({
      kind: 'mouse_button',
      display_id: 'display-0',
      x: c.x,
      y: c.y,
      button: browserButtonToProtocol(e.button),
      pressed,
      modifiers: extractModifiers(e, stickyMods),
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
      modifiers: extractModifiers(e, stickyMods),
    });
  };

  const toggleStickyModifier = (id: string, hid: number) => {
    if (!canControl) return;
    const active = stickyMods.includes(id);
    if (active) {
      setStickyMods((prev) => prev.filter((m) => m !== id));
      sendHID({ kind: 'key_up', hid_code: hid });
    } else {
      setStickyMods((prev) => [...prev, id]);
      sendHID({ kind: 'key_down', hid_code: hid });
    }
  };

  const sendKeyCombo = (hidCodes: number[]) => {
    if (!canControl) return;
    for (const code of hidCodes) {
      sendHID({ kind: 'key_down', hid_code: code });
    }
    for (let i = hidCodes.length - 1; i >= 0; i--) {
      sendHID({ kind: 'key_up', hid_code: hidCodes[i] });
    }
  };

  const handleSendTypeText = (e: React.FormEvent) => {
    e.preventDefault();
    if (!canControl || !typeTextDraft) return;
    sendHID({ kind: 'type_text', text: typeTextDraft });
    setTypeTextDraft('');
    setTypeTextOpen(false);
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
  const incomingFileOffers = transfers.filter(
    (t) => t.status === 'offered' && t.sender_peer_id !== 'p_host',
  );
  const anyControlGranted = approvedGuests.some((p) => p.input_granted);
  const shareUrl = hostRoom ? api.shareURL(hostRoom, tailnetStatus) : '';
  const shareIpUrl = hostRoom ? api.shareIPURL(hostRoom, tailnetStatus) : null;

  const activeQrUrl = qrMode === 'ip' && shareIpUrl ? shareIpUrl : shareUrl;
  const qrSvg = useMemo(() => {
    if (!qrOpen || !activeQrUrl) return null;
    try {
      return qrMatrixToSVG(generateQRMatrix(activeQrUrl), 4);
    } catch {
      return null;
    }
  }, [qrOpen, activeQrUrl]);

  const rttMs =
    rtcSnap.hostStats?.rtt_ms && rtcSnap.hostStats.rtt_ms > 0
      ? Math.round(rtcSnap.hostStats.rtt_ms)
      : rtcSnap.localRttMs !== null
        ? Math.round(rtcSnap.localRttMs)
        : null;

  const inputReady = roomStats?.input_ready ?? hostHealth?.input_ready ?? true;
  const inputBackend = roomStats?.input_backend ?? hostHealth?.input_backend ?? '';
  const inputHint = roomStats?.input_hint ?? hostHealth?.input_hint ?? '';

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
                  ? `Sharing screen · ${approvedGuests.length} viewer${approvedGuests.length === 1 ? '' : 's'}${hostHealth?.host_os ? ` · ${hostHealth.host_os}` : ''}`
                  : `Screen paused · ${approvedGuests.length} viewer${approvedGuests.length === 1 ? '' : 's'}${hostHealth?.host_os ? ` · ${hostHealth.host_os}` : ''}`
                : rtcSnap.connectionState === 'connected'
                  ? `${t('session.connected')}${rttMs !== null ? ` · ${rttMs}ms` : ''} (${rtcSnap.relayed ? t('session.relay') : t('session.direct')})`
                  : `${t('session.connecting')} (${rtcSnap.connectionState})`}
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
              {copiedKey === 'link' ? 'Copied!' : 'Invite Link'}
            </button>
            {shareIpUrl && (
              <>
                <span className="text-slate-700">|</span>
                <button
                  type="button"
                  title="Use this direct Tailscale IP link if a browser blocks *.ts.net DNS (e.g. NextDNS or Chrome Secure DNS)"
                  onClick={() => void handleCopy('ip-link', shareIpUrl)}
                  className="inline-flex items-center gap-1 text-slate-300 transition hover:text-white"
                >
                  {copiedKey === 'ip-link' ? (
                    <Check className="h-3.5 w-3.5 text-emerald-400" />
                  ) : (
                    <Copy className="h-3 w-3" />
                  )}
                  {copiedKey === 'ip-link' ? 'Copied IP!' : 'IP Link'}
                </button>
              </>
            )}
            <span className="text-slate-700">|</span>
            <button
              type="button"
              aria-label="Show QR code"
              title="Scan QR code to join from phone, iPad, or Mac"
              onClick={() => setQrOpen(true)}
              className="inline-flex items-center gap-1 text-slate-300 transition hover:text-white"
            >
              <QrCode className="h-3.5 w-3.5" />
              QR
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
                  title="Revoke all remote control immediately (Ctrl+Alt+Shift+Backspace)"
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
                    ? 'border-amber-500/50 bg-amber-500/15 text-amber-200'
                    : 'border-slate-700 bg-slate-950 text-slate-300'
                }`}
              >
                {rtcSnap.inputGranted ? (
                  <>
                    <MousePointer2 className="h-3.5 w-3.5" />
                    {t('session.controlOn')}
                  </>
                ) : (
                  <>
                    <ShieldCheck className="h-3.5 w-3.5 text-emerald-400" />
                    {t('session.viewOnly')}
                  </>
                )}
              </span>
              <button
                type="button"
                aria-pressed={hudVisible}
                aria-label={hudVisible ? t('hud.hide') : t('hud.show')}
                title={hudVisible ? t('hud.hide') : t('hud.show')}
                onClick={() => setHudVisible((v) => !v)}
                className={`rounded-xl border px-2.5 py-1.5 text-xs transition ${
                  hudVisible
                    ? 'border-sky-500/40 bg-sky-500/15 text-sky-200'
                    : 'border-slate-800 bg-slate-950 text-slate-300 hover:text-white'
                }`}
              >
                <Activity className="h-3.5 w-3.5" />
              </button>
              <button
                type="button"
                aria-label={audioMuted ? 'Unmute remote audio' : 'Mute remote audio'}
                title={audioMuted ? 'Unmute remote desktop audio' : 'Mute remote desktop audio'}
                onClick={() => setAudioMuted((m) => !m)}
                className={`rounded-xl border px-2.5 py-1.5 text-xs transition ${
                  audioMuted
                    ? 'border-slate-800 bg-slate-950 text-slate-400 hover:text-white'
                    : 'border-emerald-500/40 bg-emerald-500/15 text-emerald-200'
                }`}
              >
                {audioMuted ? (
                  <VolumeX className="h-3.5 w-3.5" />
                ) : (
                  <Volume2 className="h-3.5 w-3.5" />
                )}
              </button>
              <button
                type="button"
                aria-label="Toggle fit mode"
                title={fitMode === 'fit' ? t('session.nativePixels') : t('session.fitToScreen')}
                onClick={() => setFitMode((m) => (m === 'fit' ? 'native' : 'fit'))}
                className="rounded-xl border border-slate-800 bg-slate-950 px-2.5 py-1.5 text-xs text-slate-300 hover:text-white"
              >
                <Expand className="h-3.5 w-3.5" />
              </button>
              <button
                type="button"
                aria-label="Toggle fullscreen"
                title={t('session.fullscreen')}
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
                  {t('session.leave')}
                </button>
              )}
            </>
          )}

          <LanguageSwitcher className="ml-1" />

          {/* Drawer Toggles — Meet, Chat, Files, Clipboard available for BOTH Host and Viewer */}
          <div className="ml-1 flex items-center gap-1 border-l border-slate-800 pl-2">
            <button
              type="button"
              aria-label={meetLocal.micOn ? 'Mute microphone' : 'Unmute microphone'}
              title={meetLocal.micOn ? 'Mute Meet mic' : 'Join Meet voice (unmute mic)'}
              onClick={handleToggleMeetMic}
              className={`rounded-xl p-1.5 transition ${
                meetLocal.micOn
                  ? 'bg-emerald-500/20 text-emerald-300 hover:bg-emerald-500/30'
                  : 'text-slate-400 hover:bg-slate-800 hover:text-white'
              }`}
            >
              {meetLocal.micOn ? <Mic className="h-4 w-4" /> : <MicOff className="h-4 w-4" />}
            </button>
            <button
              type="button"
              aria-label="Meet voice & video"
              title="Meet voice & video call"
              onClick={() => openDrawer('meet')}
              className={`relative rounded-xl p-1.5 transition ${
                drawer === 'meet'
                  ? 'bg-sky-500/20 text-sky-200'
                  : meetPeers.length > 0 || meetLocal.camOn
                    ? 'text-emerald-300 hover:bg-slate-800'
                    : 'text-slate-400 hover:bg-slate-800 hover:text-white'
              }`}
            >
              <Video className="h-4 w-4" />
              {meetPeers.length > 0 && (
                <span className="absolute -top-1 -right-1 flex h-4 min-w-4 items-center justify-center rounded-full bg-emerald-400 px-1 text-[10px] font-bold text-slate-950">
                  {meetPeers.length}
                </span>
              )}
            </button>
            {isHost && (
              <button
                type="button"
                aria-label="People"
                onClick={() => openDrawer('people')}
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
              onClick={() => openDrawer('chat')}
              className={`relative rounded-xl p-1.5 transition ${
                drawer === 'chat'
                  ? 'bg-sky-500/20 text-sky-200'
                  : 'text-slate-400 hover:bg-slate-800 hover:text-white'
              }`}
            >
              <MessageSquare className="h-4 w-4" />
              {unreadChat > 0 && (
                <span className="absolute -top-1 -right-1 flex h-4 min-w-4 items-center justify-center rounded-full bg-amber-400 px-1 text-[10px] font-bold text-slate-950">
                  {unreadChat}
                </span>
              )}
            </button>
            <button
              type="button"
              aria-label="Files"
              onClick={() => openDrawer('files')}
              className={`relative rounded-xl p-1.5 transition ${
                drawer === 'files'
                  ? 'bg-sky-500/20 text-sky-200'
                  : 'text-slate-400 hover:bg-slate-800 hover:text-white'
              }`}
            >
              <FolderSync className="h-4 w-4" />
              {(unreadFiles > 0 || (isHost && incomingFileOffers.length > 0)) && (
                <span className="absolute -top-1 -right-1 flex h-4 min-w-4 items-center justify-center rounded-full bg-emerald-400 px-1 text-[10px] font-bold text-slate-950">
                  {isHost && incomingFileOffers.length > 0
                    ? incomingFileOffers.length
                    : unreadFiles}
                </span>
              )}
            </button>
            {isHost && (
              <button
                type="button"
                aria-label="Native capture"
                onClick={() => openDrawer('capture')}
                className={`relative rounded-xl p-1.5 transition ${
                  drawer === 'capture'
                    ? 'bg-sky-500/20 text-sky-200'
                    : 'text-slate-400 hover:bg-slate-800 hover:text-white'
                }`}
              >
                <Monitor className="h-4 w-4" />
              </button>
            )}
            <button
              type="button"
              aria-label="Clipboard"
              onClick={() => openDrawer('clipboard')}
              className={`relative rounded-xl p-1.5 transition ${
                drawer === 'clipboard'
                  ? 'bg-sky-500/20 text-sky-200'
                  : 'text-slate-400 hover:bg-slate-800 hover:text-white'
              }`}
            >
              <ClipboardCheck className="h-4 w-4" />
              {unreadClipboard > 0 && (
                <span className="absolute -top-1 -right-1 flex h-4 min-w-4 items-center justify-center rounded-full bg-sky-400 px-1 text-[10px] font-bold text-slate-950">
                  {unreadClipboard}
                </span>
              )}
            </button>
          </div>
        </div>
      </div>

      {/* Viewer Compact Remote Control Toolbar (only when Control is active) */}
      {canControl && (
        <div className="flex flex-wrap items-center justify-between gap-2 rounded-2xl border border-amber-500/30 bg-amber-500/5 px-3.5 py-2 text-xs">
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="mr-1 text-[11px] font-medium text-amber-200/90">Keys:</span>
            {STICKY_MODIFIERS.map((mod) => {
              const active = stickyMods.includes(mod.id);
              return (
                <button
                  key={mod.id}
                  type="button"
                  onClick={() => toggleStickyModifier(mod.id, mod.hid)}
                  className={`rounded-lg border px-2 py-0.5 text-[11px] font-medium transition ${
                    active
                      ? 'border-amber-400 bg-amber-400 text-slate-950'
                      : 'border-slate-700 bg-slate-950 text-slate-300 hover:text-white'
                  }`}
                >
                  {mod.label}
                </button>
              );
            })}
            <span className="mx-1 text-slate-700">|</span>
            <button
              type="button"
              onClick={() => sendKeyCombo([41])}
              className="rounded-lg border border-slate-700 bg-slate-950 px-2 py-0.5 text-[11px] text-slate-300 hover:text-white"
            >
              Esc
            </button>
            <button
              type="button"
              onClick={() => sendKeyCombo([43])}
              className="rounded-lg border border-slate-700 bg-slate-950 px-2 py-0.5 text-[11px] text-slate-300 hover:text-white"
            >
              Tab
            </button>
            <button
              type="button"
              onClick={() => sendKeyCombo([224, 6])}
              className="rounded-lg border border-slate-700 bg-slate-950 px-2 py-0.5 text-[11px] text-slate-300 hover:text-white"
            >
              Ctrl+C
            </button>
            <button
              type="button"
              onClick={() => sendKeyCombo([224, 25])}
              className="rounded-lg border border-slate-700 bg-slate-950 px-2 py-0.5 text-[11px] text-slate-300 hover:text-white"
            >
              Ctrl+V
            </button>
            <button
              type="button"
              onClick={() => setTypeTextOpen((v) => !v)}
              className={`inline-flex items-center gap-1 rounded-lg border px-2 py-0.5 text-[11px] font-medium transition ${
                typeTextOpen
                  ? 'border-sky-400 bg-sky-500/20 text-sky-200'
                  : 'border-slate-700 bg-slate-950 text-slate-300 hover:text-white'
              }`}
            >
              <Keyboard className="h-3 w-3" />
              Type Text
            </button>
          </div>
          <button
            type="button"
            onClick={() => {
              setStickyMods([]);
              sendHID({ kind: 'release_all' });
            }}
            className="text-[11px] text-slate-400 hover:text-white"
          >
            Release Keys
          </button>

          {typeTextOpen && (
            <form
              onSubmit={handleSendTypeText}
              className="mt-1 flex w-full items-center gap-2 border-t border-slate-800/80 pt-2"
            >
              <input
                type="text"
                value={typeTextDraft}
                onChange={(e) => setTypeTextDraft(e.target.value)}
                placeholder="Type text to inject directly on remote keyboard..."
                className="flex-1 rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1 text-xs text-white focus:border-sky-500 focus:outline-none"
              />
              <button
                type="submit"
                className="rounded-lg bg-sky-500 px-3 py-1 text-xs font-semibold text-slate-950 hover:bg-sky-400"
              >
                Type
              </button>
            </form>
          )}
        </div>
      )}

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

      {/* Inline Incoming File Offer Banner (Host only) */}
      {isHost && incomingFileOffers.length > 0 && (
        <div className="space-y-2">
          {incomingFileOffers.map((tr) => (
            <div
              key={tr.id}
              className="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-emerald-500/40 bg-emerald-500/10 px-4 py-2.5 text-xs"
            >
              <div className="flex items-center gap-2">
                <FileUp className="h-4 w-4 text-emerald-400" />
                <span className="font-semibold text-white">{tr.sender_name || 'Viewer'}</span>
                <span className="text-slate-300">wants to send</span>
                <span className="font-mono text-emerald-200">{tr.safe_file_name}</span>
                <span className="text-slate-400">({formatSize(tr.size_bytes)})</span>
              </div>
              <div className="flex items-center gap-2">
                <button
                  type="button"
                  onClick={() => void handleHostTransferDecision(tr.id, true)}
                  className="rounded-xl bg-emerald-500 px-3 py-1 font-semibold text-slate-950 hover:bg-emerald-400"
                >
                  Accept File
                </button>
                <button
                  type="button"
                  onClick={() => void handleHostTransferDecision(tr.id, false)}
                  className="rounded-xl border border-rose-500/40 bg-rose-500/10 px-3 py-1 text-rose-200 hover:bg-rose-500/20"
                >
                  Decline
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

      {/* Main Stage (with Drag & Drop File Transfer) + Optional Collapsible Right Drawer */}
      <div className="flex flex-col gap-3 lg:flex-row">
        {isHost ? (
          <section
            ref={stageRef}
            aria-label="Host screen preview and file drop zone"
            onDragOver={handleStageDragOver}
            onDragLeave={handleStageDragLeave}
            onDrop={handleStageDrop}
            className={`relative flex min-h-[62vh] flex-1 select-none items-center justify-center overflow-hidden rounded-2xl border bg-slate-950 transition ${
              dragOver ? 'border-sky-400 ring-2 ring-sky-400/30' : 'border-slate-800'
            }`}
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
                  Uses your OS native screen picker (Wayland, macOS, or Windows). Drop files
                  anywhere here to share with viewers.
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
            {dragOver && (
              <div className="pointer-events-none absolute inset-0 flex items-center justify-center bg-slate-950/80 backdrop-blur-xs">
                <div className="flex flex-col items-center gap-2 rounded-2xl border border-dashed border-sky-400 bg-sky-500/10 px-8 py-6 text-center">
                  <FileUp className="h-8 w-8 text-sky-400" />
                  <p className="text-sm font-semibold text-white">Drop file to share with room</p>
                  <p className="text-xs text-slate-300">Resumable HTTPS · SHA-256 verified</p>
                </div>
              </div>
            )}
          </section>
        ) : (
          <div
            ref={stageRef}
            role="application"
            aria-label={t('session.remoteScreen')}
            onDragOver={handleStageDragOver}
            onDragLeave={handleStageDragLeave}
            onDrop={handleStageDrop}
            onPointerMove={handlePointerMove}
            onPointerDown={(e) => handlePointerButton(e, true)}
            onPointerUp={(e) => handlePointerButton(e, false)}
            onPointerCancel={() => {
              if (canControl) sendHID({ kind: 'release_all' });
            }}
            onContextMenu={(e) => e.preventDefault()}
            onWheel={handleWheel}
            className={`relative flex min-h-[62vh] flex-1 select-none items-center justify-center overflow-hidden rounded-2xl border bg-slate-950 transition ${
              dragOver
                ? 'border-sky-400 ring-2 ring-sky-400/30'
                : canControl
                  ? 'cursor-crosshair border-amber-500/60 ring-1 ring-amber-500/30'
                  : 'border-slate-800'
            }`}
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
              muted={audioMuted}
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
            <RemoteTouchLayer
              stageRef={stageRef}
              videoRef={remoteVideoRef}
              enabled={canControl}
              send={sendHID}
              fitMode={fitMode}
            />
            {hudVisible && (
              <div
                data-touch-ui="true"
                onPointerDown={(e) => e.stopPropagation()}
                onPointerMove={(e) => e.stopPropagation()}
                onPointerUp={(e) => e.stopPropagation()}
                onWheel={(e) => e.stopPropagation()}
                className="absolute top-3 left-3 z-30 max-w-[92%]"
              >
                <StatsHud
                  getPc={() => rtcRef.current?.getPeerConnection() ?? null}
                  hostStats={rtcSnap.hostStats}
                  visible={hudVisible}
                />
              </div>
            )}
            {!remoteVideoReady && (
              <div className="pointer-events-none absolute inset-0 flex flex-col items-center justify-center p-6 text-center">
                <div className="h-9 w-9 animate-spin rounded-full border-2 border-slate-700 border-t-sky-400" />
                <p className="mt-4 text-sm font-medium text-slate-200">
                  {rtcSnap.connectionState === 'connected'
                    ? t('session.waitingForHost')
                    : t('session.connecting')}
                </p>
                <p className="mt-1 text-xs text-slate-500">
                  {t('session.videoStartsAutomatically')} {t('session.dropFilesHint')}
                </p>
              </div>
            )}
            {dragOver && (
              <div className="pointer-events-none absolute inset-0 flex items-center justify-center bg-slate-950/80 backdrop-blur-xs">
                <div className="flex flex-col items-center gap-2 rounded-2xl border border-dashed border-sky-400 bg-sky-500/10 px-8 py-6 text-center">
                  <FileUp className="h-8 w-8 text-sky-400" />
                  <p className="text-sm font-semibold text-white">Drop file to send to host</p>
                  <p className="text-xs text-slate-300">Host approves · SHA-256 verified</p>
                </div>
              </div>
            )}
          </div>
        )}

        {/* Clean Collapsible Right Sidebar */}
        {drawer && (
          <aside className="flex max-h-[78vh] w-full shrink-0 flex-col rounded-2xl border border-slate-800 bg-slate-900/80 lg:w-80">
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
                <div className="rounded-xl border border-slate-800 bg-slate-950/70 p-2.5 text-[11px]">
                  <div className="flex items-center justify-between">
                    <span className="font-medium text-slate-300">Remote Control Engine</span>
                    <span
                      className={`rounded-full px-2 py-0.5 font-medium ${
                        inputReady
                          ? 'bg-emerald-500/15 text-emerald-300'
                          : 'bg-amber-500/15 text-amber-300'
                      }`}
                    >
                      {inputReady ? 'Ready' : 'Setup Needed'}
                    </span>
                  </div>
                  <p className="mt-1 font-mono text-[10px] text-slate-400">
                    {hostHealth?.host_os ?? 'host'} · {inputBackend || 'native'}
                    {roomStats?.injected_events ? ` · ${roomStats.injected_events} events` : ''}
                  </p>
                  {!inputReady && inputHint && (
                    <p className="mt-1 text-amber-200/90">{inputHint}</p>
                  )}
                  {roomStats?.last_input_error && (
                    <p className="mt-1 text-rose-300">Last error: {roomStats.last_input_error}</p>
                  )}
                </div>

                {approvedGuests.length === 0 ? (
                  <p className="text-xs text-slate-500">
                    Share the invite link, IP link, or QR code above to invite viewers.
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
                    messages.map((m) => {
                      const isSelf = isHost
                        ? m.sender_id === 'p_host'
                        : m.sender_id === viewerParticipantId;
                      return (
                        <div
                          key={m.message_id}
                          className={`rounded-xl border p-2.5 text-xs ${
                            isSelf
                              ? 'border-sky-500/30 bg-sky-500/10'
                              : 'border-slate-800 bg-slate-950/70'
                          }`}
                        >
                          <div className="flex items-center justify-between gap-2">
                            <p className="font-semibold text-sky-300">
                              {m.sender_name}
                              {isSelf ? ' (You)' : ''}
                            </p>
                            <span className="text-[10px] text-slate-500">
                              {formatTime(m.sent_at)}
                            </span>
                          </div>
                          <p className="mt-1 whitespace-pre-wrap break-words text-slate-200">
                            {m.body}
                          </p>
                        </div>
                      );
                    })
                  )}
                  <div ref={chatEndRef} />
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
                    disabled={chatSending || !chatDraft.trim()}
                    aria-label="Send message"
                    className="rounded-xl bg-sky-500 p-2 text-slate-950 hover:bg-sky-400 disabled:opacity-50"
                  >
                    <Send className="h-3.5 w-3.5" />
                  </button>
                </form>
              </>
            )}

            {drawer === 'files' && (
              <section
                aria-label="Shared files drop zone"
                onDragOver={handleStageDragOver}
                onDragLeave={handleStageDragLeave}
                onDrop={handleStageDrop}
                className="flex-1 space-y-3 overflow-y-auto p-4"
              >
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
                  disabled={Boolean(uploadingName)}
                  onClick={() => fileInputRef.current?.click()}
                  className="flex w-full flex-col items-center justify-center gap-1 rounded-xl border border-dashed border-slate-700 bg-slate-950/60 py-3.5 text-xs font-medium text-sky-300 hover:border-sky-500/50 disabled:opacity-50"
                >
                  <span className="inline-flex items-center gap-1.5">
                    <FileUp className="h-4 w-4" />
                    {uploadingName ? `Uploading ${uploadingName}...` : 'Choose or Drop Files'}
                  </span>
                  <span className="text-[10px] text-slate-500">
                    Resumable · SHA-256 integrity checked
                  </span>
                </button>

                {transfers.length === 0 ? (
                  <p className="text-center text-xs text-slate-500">
                    No shared files in this room.
                  </p>
                ) : (
                  <div className="space-y-2">
                    {transfers.map((tr) => {
                      const pct =
                        tr.size_bytes > 0
                          ? Math.min(100, Math.round((tr.bytes_transferred / tr.size_bytes) * 100))
                          : tr.status === 'completed'
                            ? 100
                            : 0;
                      const downloadHref = isHost
                        ? api.downloadTransferURL(tr.id)
                        : api.downloadRoomTransferURL(
                            viewerRoomId,
                            tr.id,
                            viewerParticipantId,
                            viewerToken,
                          );
                      const canCancel =
                        (tr.status === 'offered' ||
                          tr.status === 'approved' ||
                          tr.status === 'in_progress') &&
                        (isHost || tr.sender_peer_id === viewerParticipantId);
                      return (
                        <div
                          key={tr.id}
                          className="space-y-2 rounded-xl border border-slate-800 bg-slate-950/70 px-3 py-2.5 text-xs"
                        >
                          <div className="flex items-start justify-between gap-2">
                            <div className="min-w-0">
                              <p className="truncate font-mono text-slate-100">
                                {tr.safe_file_name}
                              </p>
                              <p className="text-[11px] text-slate-500">
                                {formatSize(tr.size_bytes)}
                                {tr.sender_name ? ` · ${tr.sender_name}` : ''}
                                {` · ${
                                  tr.status === 'completed'
                                    ? 'Verified'
                                    : tr.status === 'in_progress'
                                      ? `${pct}%`
                                      : tr.status === 'offered'
                                        ? 'Waiting approval'
                                        : tr.status
                                }`}
                              </p>
                            </div>
                            <div className="flex shrink-0 items-center gap-1">
                              {tr.status === 'completed' && (
                                <a
                                  href={downloadHref}
                                  download={tr.safe_file_name}
                                  className="inline-flex items-center gap-1 rounded-lg border border-sky-500/40 bg-sky-500/10 px-2 py-1 font-medium text-sky-200 hover:bg-sky-500/20"
                                >
                                  <Download className="h-3.5 w-3.5" />
                                  Save
                                </a>
                              )}
                              {canCancel && (
                                <button
                                  type="button"
                                  aria-label="Cancel transfer"
                                  onClick={() => void handleCancelTransfer(tr.id)}
                                  className="rounded-lg border border-slate-700 p-1 text-slate-400 hover:border-rose-500/50 hover:text-rose-300"
                                >
                                  <X className="h-3 w-3" />
                                </button>
                              )}
                            </div>
                          </div>

                          {(tr.status === 'in_progress' || tr.status === 'approved') && (
                            <div className="h-1.5 w-full overflow-hidden rounded-full bg-slate-800">
                              <div
                                className="h-full bg-sky-400 transition-all"
                                style={{ width: `${pct}%` }}
                              />
                            </div>
                          )}

                          {isHost && tr.status === 'offered' && (
                            <div className="flex items-center gap-1.5">
                              <button
                                type="button"
                                onClick={() => void handleHostTransferDecision(tr.id, true)}
                                className="flex-1 rounded-lg bg-emerald-500 py-1 font-semibold text-slate-950 hover:bg-emerald-400"
                              >
                                Accept
                              </button>
                              <button
                                type="button"
                                onClick={() => void handleHostTransferDecision(tr.id, false)}
                                className="flex-1 rounded-lg border border-rose-500/40 bg-rose-500/10 py-1 text-rose-200 hover:bg-rose-500/20"
                              >
                                Decline
                              </button>
                            </div>
                          )}
                        </div>
                      );
                    })}
                  </div>
                )}
              </section>
            )}

            {drawer === 'capture' && isHost && (
              <div className="flex-1 overflow-y-auto p-4">
                <NativeCapturePanel />
              </div>
            )}

            {drawer === 'meet' && (
              <div className="flex-1 overflow-y-auto p-4">
                <MeetStatusPanel
                  roomId={activeRoomId}
                  auth={
                    !isHost && viewerParticipantId && viewerToken
                      ? { participantId: viewerParticipantId, token: viewerToken }
                      : undefined
                  }
                  selfLabel={
                    isHost
                      ? `${hostRoom?.host_name ?? 'Host'} (Host)`
                      : viewerSession?.displayName || 'Viewer'
                  }
                  localMeet={meetLocal}
                  remotePeers={meetPeers}
                  onToggleMic={handleToggleMeetMic}
                  onToggleCam={handleToggleMeetCam}
                  onLeaveMeet={handleLeaveMeet}
                />
              </div>
            )}

            {drawer === 'clipboard' && (
              <div className="flex flex-1 flex-col gap-3 overflow-y-auto p-4">
                <button
                  type="button"
                  onClick={() => void handleGrabAndSyncClipboard()}
                  className="inline-flex w-full items-center justify-center gap-1.5 rounded-xl border border-sky-500/40 bg-sky-500/10 py-2 text-xs font-medium text-sky-200 transition hover:bg-sky-500/20"
                >
                  <ClipboardPaste className="h-3.5 w-3.5" />
                  Send My Clipboard Now
                </button>
                <form onSubmit={(e) => void handleSyncClipboard(e)} className="space-y-2">
                  <textarea
                    rows={3}
                    value={clipboardText}
                    onChange={(e) => setClipboardText(e.target.value)}
                    placeholder="Or paste text here to sync..."
                    className="w-full rounded-xl border border-slate-700 bg-slate-950 p-2.5 text-xs text-white focus:border-sky-500 focus:outline-none"
                  />
                  <label className="flex items-center gap-2 text-[11px] text-slate-400">
                    <input
                      type="checkbox"
                      checked={clipboardSensitive}
                      onChange={(e) => setClipboardSensitive(e.target.checked)}
                      className="h-3.5 w-3.5 rounded border-slate-700 bg-slate-950"
                    />
                    Mark as sensitive (host drops it, never synced)
                  </label>
                  <button
                    type="submit"
                    disabled={!clipboardText.trim()}
                    className="w-full rounded-xl bg-emerald-500 py-2 text-xs font-semibold text-slate-950 hover:bg-emerald-400 disabled:opacity-50"
                  >
                    Sync Clipboard
                  </button>
                  {clipboardMsg && <p className="text-[11px] text-slate-300">{clipboardMsg}</p>}
                </form>

                {clipboardFeed.length > 0 && (
                  <div className="space-y-2 border-t border-slate-800 pt-3">
                    <p className="text-[11px] font-semibold uppercase tracking-wider text-slate-400">
                      Synced Clips
                    </p>
                    {clipboardFeed.slice(0, 8).map((ev) => {
                      const decoded = decodeUTF8Base64(ev.content_base64);
                      return (
                        <div
                          key={ev.event_id}
                          className="flex items-start justify-between gap-2 rounded-xl border border-slate-800 bg-slate-950/70 p-2.5 text-xs"
                        >
                          <p className="line-clamp-3 flex-1 break-all text-slate-200">{decoded}</p>
                          <button
                            type="button"
                            onClick={() => void handleCopy(ev.event_id, decoded)}
                            className="shrink-0 text-sky-300 hover:text-sky-200"
                            aria-label="Copy synced text"
                          >
                            {copiedKey === ev.event_id ? (
                              <Check className="h-3.5 w-3.5 text-emerald-400" />
                            ) : (
                              <Copy className="h-3.5 w-3.5" />
                            )}
                          </button>
                        </div>
                      );
                    })}
                  </div>
                )}
              </div>
            )}
          </aside>
        )}
      </div>

      {/* Persistent hidden audio playback for remote Meet voice streams even when drawer is closed */}
      <MeetAudioRenderer peers={meetPeers} />

      {/* Host QR Invite Modal */}
      {isHost && qrOpen && hostRoom && (
        <div
          role="dialog"
          aria-modal="true"
          aria-label="Session QR Code"
          className="fixed inset-0 z-50 flex items-center justify-center p-4"
        >
          <button
            type="button"
            aria-label="Close QR dialog"
            onClick={() => setQrOpen(false)}
            className="absolute inset-0 bg-slate-950/80 backdrop-blur-xs"
          />
          <div className="relative z-10 w-full max-w-sm space-y-4 rounded-2xl border border-slate-800 bg-slate-900 p-5 shadow-2xl">
            <div className="flex items-center justify-between">
              <h3 className="text-sm font-semibold text-white">Scan to Join Session</h3>
              <button
                type="button"
                onClick={() => setQrOpen(false)}
                className="text-slate-400 hover:text-white"
              >
                <X className="h-4 w-4" />
              </button>
            </div>

            {shareIpUrl && (
              <div className="flex gap-1.5 rounded-xl bg-slate-950 p-1 text-xs">
                <button
                  type="button"
                  onClick={() => setQrMode('dns')}
                  className={`flex-1 rounded-lg py-1.5 font-medium transition ${
                    qrMode === 'dns'
                      ? 'bg-sky-500 text-slate-950'
                      : 'text-slate-400 hover:text-white'
                  }`}
                >
                  MagicDNS (HTTPS)
                </button>
                <button
                  type="button"
                  onClick={() => setQrMode('ip')}
                  className={`flex-1 rounded-lg py-1.5 font-medium transition ${
                    qrMode === 'ip'
                      ? 'bg-sky-500 text-slate-950'
                      : 'text-slate-400 hover:text-white'
                  }`}
                >
                  Direct IP (DNS-Bypass)
                </button>
              </div>
            )}

            <div className="flex justify-center rounded-2xl bg-white p-4">
              {qrSvg ? (
                <svg
                  viewBox={`0 0 ${qrSvg.viewBoxSize} ${qrSvg.viewBoxSize}`}
                  className="h-56 w-56"
                  shapeRendering="crispEdges"
                  role="img"
                  aria-label="Session invite QR code"
                >
                  <rect width={qrSvg.viewBoxSize} height={qrSvg.viewBoxSize} fill="#ffffff" />
                  <path d={qrSvg.path} fill="#0f172a" />
                </svg>
              ) : (
                <p className="py-12 text-xs text-slate-500">URL too long for QR code</p>
              )}
            </div>

            <div className="flex items-center justify-between rounded-xl border border-slate-800 bg-slate-950 px-3 py-2 text-xs">
              <span className="text-slate-400">6-digit PIN</span>
              <span className="font-mono text-base font-bold tracking-widest text-amber-300">
                {hostRoom.pin}
              </span>
            </div>

            <div className="flex items-center gap-2">
              <input
                type="text"
                readOnly
                value={activeQrUrl}
                className="flex-1 truncate rounded-xl border border-slate-800 bg-slate-950 px-3 py-1.5 font-mono text-[11px] text-slate-300"
              />
              <button
                type="button"
                onClick={() => void handleCopy('qr-url', activeQrUrl)}
                className="inline-flex items-center gap-1 rounded-xl bg-sky-500 px-3 py-1.5 text-xs font-semibold text-slate-950 hover:bg-sky-400"
              >
                {copiedKey === 'qr-url' ? (
                  <Check className="h-3.5 w-3.5" />
                ) : (
                  <Copy className="h-3.5 w-3.5" />
                )}
                {copiedKey === 'qr-url' ? 'Copied' : 'Copy'}
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
