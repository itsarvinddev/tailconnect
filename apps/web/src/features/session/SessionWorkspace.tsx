import type {
  AnnotationEvent,
  CaptureStatusResponse,
  ChatMessage,
  ClipboardEvent,
  CursorShapeEvent,
  HealthResponse,
  InputEvent,
  MeetParticipant,
  RemoteCursorEvent,
  Room,
  RoomShareControlState,
  RoomStatsResponse,
  SignalEnvelope,
  TailnetStatusResponse,
  TransferDestination,
  TransferRecord,
} from '@tailassist/protocol';
import {
  Activity,
  ArrowLeft,
  Camera,
  Check,
  CircleDot,
  Copy,
  Crosshair,
  Download,
  Expand,
  Eye,
  EyeOff,
  FileText,
  FileUp,
  Focus,
  Image as ImageIcon,
  Keyboard,
  LayoutGrid,
  Link2,
  Lock,
  LockOpen,
  Maximize2,
  MessageSquare,
  Mic,
  MicOff,
  Monitor,
  MonitorOff,
  MonitorUp,
  MousePointer2,
  OctagonAlert,
  PanelRight,
  PenTool,
  Plus,
  QrCode,
  Send,
  ShieldCheck,
  Square,
  Trash2,
  Undo2,
  UserCheck,
  Users,
  UserX,
  Video,
  VideoOff,
  Volume2,
  VolumeX,
  X,
} from 'lucide-react';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { NativeCapturePanel } from '../../components/capture/NativeCapturePanel';
import { StatsHud } from '../../components/hud/StatsHud';
import { LanguageSwitcher } from '../../components/LanguageSwitcher';
import { MeetStageGrid } from '../../components/meet/MeetStageGrid';
import { MeetAudioRenderer, MeetStatusPanel } from '../../components/meet/MeetStatusPanel';
import { AnnotationCanvas, type LiveRemoteCursor } from '../../components/session/AnnotationCanvas';
import { ShortcutSheetDialog } from '../../components/session/ShortcutSheetDialog';
import { ThemeSwitcher } from '../../components/ThemeSwitcher';
import { RemoteTouchLayer } from '../../components/touch/RemoteTouchLayer';
import {
  ANNOTATION_PALETTE,
  AnnotationStore,
  type AnnotationTool,
  defaultActorColor,
} from '../../lib/annotations';
import { api, type LocalShareStatusResponse } from '../../lib/api';
import { applyAudioSinkId, loadPreferredDevices } from '../../lib/audio/devices';
import {
  isNoiseSuppressionSupported,
  loadIncomingDenoiseEnabled,
  loadNoiseSuppressionMode,
  type NoiseSuppressionMode,
  saveIncomingDenoiseEnabled,
} from '../../lib/audio/noiseSuppression';
import { loadPttEnabled, savePttEnabled, shouldHandlePttKey } from '../../lib/audio/ptt';
import { collectDroppedFiles, type DroppedFile } from '../../lib/dropEntries';
import {
  browserButtonToProtocol,
  browserKeyToHID,
  extractModifiers,
  isLocalMacOS,
  isMacOSName,
  isModifierHID,
  normalizePointerInViewport,
  normalizeWheelDelta,
  remapCrossOSKey,
} from '../../lib/hid';
import { useI18n } from '../../lib/i18n';
import { participantInitials, resolveParticipantLabel } from '../../lib/meet';
import type { MeetStageParticipant, StageViewMode } from '../../lib/meetLayout';
import { generateQRMatrix, qrMatrixToSVG } from '../../lib/qrcode';
import {
  formatRecordingDuration,
  isSessionRecordingSupported,
  type RecordingResult,
  SessionRecorder,
  triggerRecordingDownload,
} from '../../lib/recorder';
import {
  loadRemoteControlPrefs,
  type RemoteControlPrefs,
  subscribeRemoteControlPrefs,
} from '../../lib/remotePrefs';
import { getApiBasePath } from '../../lib/remoteTarget';
import { captureVideoScreenshot } from '../../lib/screenshot';
import { resolveSessionShortcut } from '../../lib/shortcuts';
import {
  HOST_MEET_PEER_ID,
  type HostScreenShareState,
  INITIAL_MEET_LOCAL,
  type MeetLocalState,
  type MeetPeerStream,
  PEER_SCREEN_PUBLISHER_PREFIX,
  TailAssistHostSharer,
  TailAssistWebRTC,
  type WebRTCSessionSnapshot,
} from '../../lib/webrtc';

type DrawerTab = 'activity' | 'people' | 'capture' | 'meet' | null;

type UnifiedActivityItem =
  | { kind: 'chat'; id: string; sortTs: number; msg: ChatMessage }
  | { kind: 'file'; id: string; sortTs: number; tr: TransferRecord };

interface PendingChatAttachment {
  id: string;
  file: File;
  previewUrl?: string;
  convertedFromPaste?: boolean;
  rawText?: string;
  lineCount?: number;
}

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

  /** Viewer / Guest / Direct Remote Access mode */
  viewerSession?: {
    roomId: string;
    participantId: string;
    token: string;
    displayName?: string;
    directRemote?: boolean;
    remoteHostLabel?: string;
    remoteHostOS?: string;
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
const LONG_PASTE_CHAR_THRESHOLD = 1500;
const LONG_PASTE_LINE_THRESHOLD = 25;

function looksLikeMarkdown(text: string): boolean {
  return (
    /^#{1,6}\s+\S/m.test(text) ||
    /```[\s\S]*```/.test(text) ||
    /^\s*[-*+]\s+\S/m.test(text) ||
    /^\s*\d+\.\s+\S/m.test(text) ||
    /\[[^\]]+\]\(https?:\/\/[^)]+\)/.test(text) ||
    /^\|.+\|\s*$/m.test(text)
  );
}

function isEditableKeyboardTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  if (target.isContentEditable) return true;
  const tag = target.tagName;
  return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT';
}

function formatElapsedClock(totalSeconds: number): string {
  const s = Math.max(0, Math.floor(totalSeconds));
  const m = Math.floor(s / 60);
  const rem = s % 60;
  return `${String(m).padStart(2, '0')}:${String(rem).padStart(2, '0')}`;
}

const VALID_CSS_CURSORS = new Set([
  'default',
  'auto',
  'text',
  'vertical-text',
  'pointer',
  'crosshair',
  'move',
  'all-scroll',
  'grab',
  'grabbing',
  'ew-resize',
  'ns-resize',
  'nwse-resize',
  'nesw-resize',
  'col-resize',
  'row-resize',
  'wait',
  'progress',
  'not-allowed',
  'no-drop',
  'copy',
  'alias',
  'context-menu',
  'help',
  'zoom-in',
  'zoom-out',
  'cell',
]);

function resolveDynamicCursorCSS(shape: CursorShapeEvent | null): string {
  if (!shape) return 'default';
  const fallback = VALID_CSS_CURSORS.has(shape.shape) ? shape.shape : 'default';
  if (shape.image_png && /^[A-Za-z0-9+/=]+$/.test(shape.image_png)) {
    const maxX = shape.width && shape.width > 0 ? Math.min(63, shape.width - 1) : 63;
    const maxY = shape.height && shape.height > 0 ? Math.min(63, shape.height - 1) : 63;
    const hx = Math.max(0, Math.min(maxX, Math.round(shape.hotspot_x ?? 0)));
    const hy = Math.max(0, Math.min(maxY, Math.round(shape.hotspot_y ?? 0)));
    return `url("data:image/png;base64,${shape.image_png}") ${hx} ${hy}, ${fallback}`;
  }
  return fallback;
}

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

async function computeTextSHA256(text: string): Promise<string> {
  if (!window.crypto?.subtle) {
    return `len_${text.length}_${text.slice(0, 24)}`;
  }
  const bytes = new TextEncoder().encode(text);
  const digest = await window.crypto.subtle.digest('SHA-256', bytes);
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
  const isDirectRemote = Boolean(viewerSession?.directRemote || hostRoom?.direct_remote);
  const activeRoomId = hostRoom?.id ?? viewerSession?.roomId ?? '';
  // Subscribes the whole session subtree to locale changes.
  const { t } = useI18n();

  const [drawer, setDrawer] = useState<DrawerTab>(() => (isDirectRemote ? null : 'activity'));
  const drawerRef = useRef<DrawerTab>(drawer);
  drawerRef.current = drawer;

  const [unreadActivity, setUnreadActivity] = useState(0);
  const [togglingPin, setTogglingPin] = useState(false);
  const [inAppHudHidden, setInAppHudHidden] = useState(false);
  const [inAppHudSec, setInAppHudSec] = useState(0);
  const [dualCursorActive, setDualCursorActive] = useState(false);
  const [remotePrefs, setRemotePrefs] = useState<RemoteControlPrefs>(() =>
    loadRemoteControlPrefs(),
  );
  const [detectedRemoteOS, setDetectedRemoteOS] = useState<string>('');
  const [remoteCursorShape, setRemoteCursorShape] = useState<CursorShapeEvent | null>(null);
  const [roomClosedState, setRoomClosedState] = useState<{
    reason: string;
    secondsLeft: number;
  } | null>(null);
  const [controlRequests, setControlRequests] = useState<
    Array<{ participantId: string; displayName: string }>
  >([]);
  const [controlReqSent, setControlReqSent] = useState(false);
  const [copiedKey, setCopiedKey] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [busyId, setBusyId] = useState<string | null>(null);
  const [qrOpen, setQrOpen] = useState(false);
  const [qrMode, setQrMode] = useState<'dns' | 'ip'>('dns');
  const [dragOver, setDragOver] = useState(false);
  // Drop zones the controlled host actually offers. Empty until probed, and
  // empty means "stage only" — the viewer then hides the dock entirely.
  const [transferDestinations, setTransferDestinations] = useState<string[]>([]);
  const [dropDestination, setDropDestination] = useState<string>('downloads');

  // Ask the controlled host which drop zones it offers. A host that has not
  // enabled delivery (or a public guest that cannot reach the host-only route)
  // simply answers with an error, and the dock stays hidden.
  useEffect(() => {
    if (!activeRoomId) {
      setTransferDestinations([]);
      return;
    }
    let cancelled = false;
    void api
      .getTransferDestinations()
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
  }, [activeRoomId]);

  // Host screen share state: supports BOTH Native OS Capture (PipeWire/AVFoundation/DXGI)
  // AND browser getDisplayMedia fallback.
  const [nativeCapture, setNativeCapture] = useState<CaptureStatusResponse | null>(null);
  const [nativeStarting, setNativeStarting] = useState(false);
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

  // Unified bidirectional room state (single source of truth for Meet + Screen Share + Remote Control)
  const [roomState, setRoomState] = useState<RoomShareControlState | null>(null);
  const [hostMeetSnap, setHostMeetSnap] = useState<WebRTCSessionSnapshot>(INITIAL_RTC);
  const [hostRemoteStream, setHostRemoteStream] = useState<MediaStream | null>(null);
  const [peerScreenStreams, setPeerScreenStreams] = useState<Record<string, MediaStream>>({});

  // Joined Desktop App member local daemon bridge (native capture + loopback HID injection)
  const [localDaemonStatus, setLocalDaemonStatus] = useState<LocalShareStatusResponse | null>(null);
  const [peerShareStarting, setPeerShareStarting] = useState(false);
  const [peerBrowserShareState, setPeerBrowserShareState] = useState<HostScreenShareState>({
    active: false,
    connecting: false,
    connectionState: 'idle',
    error: null,
  });
  const [peerPreviewStream, setPeerPreviewStream] = useState<MediaStream | null>(null);
  const peerSharerRef = useRef<TailAssistHostSharer | null>(null);
  const localInputWsRef = useRef<WebSocket | null>(null);
  const isPeerSharingLocalRef = useRef(false);
  const myGrantedControllersRef = useRef<string[]>([]);

  // Viewer WebRTC + remote control ergonomics state
  const [rtcSnap, setRtcSnap] = useState<WebRTCSessionSnapshot>(INITIAL_RTC);
  const [remoteVideoReady, setRemoteVideoReady] = useState(false);
  const [audioMuted, setAudioMuted] = useState(true);
  const [fitMode, setFitMode] = useState<'fit' | 'native'>('fit');
  const [hudVisible, setHudVisible] = useState(false);
  const rtcRef = useRef<TailAssistWebRTC | null>(null);
  const remoteVideoRef = useRef<HTMLVideoElement | null>(null);
  const stageRef = useRef<HTMLDivElement | null>(null);
  const lastMoveRef = useRef(0);

  // Shared session tools: Meet Voice/Video, Chat, Files (clipboard auto-syncs silently on remote control)
  const [meetLocal, setMeetLocal] = useState<MeetLocalState>(INITIAL_MEET_LOCAL);
  const [meetPeers, setMeetPeers] = useState<MeetPeerStream[]>([]);
  const hostMeetRef = useRef<TailAssistWebRTC | null>(null);
  const [messages, setMessages] = useState<ChatMessage[]>([]);
  const [chatDraft, setChatDraft] = useState('');
  const [pendingAttachments, setPendingAttachments] = useState<PendingChatAttachment[]>([]);
  const [chatSending, setChatSending] = useState(false);
  const [transfers, setTransfers] = useState<TransferRecord[]>([]);
  const [uploadingName, setUploadingName] = useState<string | null>(null);
  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const chatInputRef = useRef<HTMLTextAreaElement | null>(null);
  const chatEndRef = useRef<HTMLDivElement | null>(null);
  const pendingViewerFilesRef = useRef<Map<string, File>>(new Map());
  const activeUploadsRef = useRef<Set<string>>(new Set());
  const lastClipboardHashRef = useRef<string>('');
  const autoClipboardActiveRef = useRef<boolean>(false);

  const openDrawer = (tab: DrawerTab) => {
    setDrawer((curr) => {
      const next = curr === tab ? null : tab;
      if (next === 'activity') setUnreadActivity(0);
      return next;
    });
  };

  // Auto-scroll unified Chat & Files feed to newest item whenever drawer is open or items arrive.
  const unifiedFeed = useMemo<UnifiedActivityItem[]>(() => {
    const toTs = (iso?: string) => {
      if (!iso) return 0;
      const ms = Date.parse(iso);
      return Number.isNaN(ms) ? 0 : ms;
    };
    const items: UnifiedActivityItem[] = [
      ...messages.map((msg) => ({
        kind: 'chat' as const,
        id: `chat:${msg.message_id}`,
        sortTs: toTs(msg.sent_at),
        msg,
      })),
      ...transfers.map((tr) => ({
        kind: 'file' as const,
        id: `file:${tr.id}`,
        sortTs: toTs(tr.created_at || tr.updated_at),
        tr,
      })),
    ];
    items.sort((a, b) => a.sortTs - b.sortTs);
    return items;
  }, [messages, transfers]);

  useEffect(() => {
    if (drawer === 'activity' && unifiedFeed.length > 0) {
      chatEndRef.current?.scrollIntoView({ behavior: 'smooth', block: 'end' });
    }
  }, [drawer, unifiedFeed.length]);

  // Close QR modal cleanly on Escape key.
  useEffect(() => {
    if (!qrOpen) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setQrOpen(false);
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [qrOpen]);

  // Primitive viewer identifiers so parent re-renders NEVER tear down WebRTC.
  const viewerRoomId = viewerSession?.roomId ?? '';
  const viewerParticipantId = viewerSession?.participantId ?? '';
  const viewerToken = viewerSession?.token ?? '';
  const myActorId = isHost ? 'p_host' : viewerParticipantId;

  const inputReady = roomStats?.input_ready ?? hostHealth?.input_ready ?? true;

  // Host sharer lifecycle: prefers Native OS Capture (works inside macOS WKWebView
  // and Linux standalone app with zero mirror loop), falling back seamlessly to
  // browser getDisplayMedia if native capture is unavailable or cancelled.
  const startHostBrowserShare = useCallback(async () => {
    if (!hostRoom?.token) return;
    setNotice(null);
    sharerRef.current?.stop();
    const sharer = new TailAssistHostSharer({
      roomId: hostRoom.id,
      token: hostRoom.token,
      onStateChange: (next) => {
        setShareState(next);
        if (!next.active && !next.connecting) {
          hostMeetRef.current?.announceScreenShare(false, false);
        }
      },
      onLocalStream: setHostPreviewStream,
    });
    sharerRef.current = sharer;
    const ok = await sharer.start();
    if (ok) {
      hostMeetRef.current?.announceScreenShare(true, inputReady);
    }
  }, [hostRoom?.id, hostRoom?.token, inputReady]);

  const startHostScreenShare = useCallback(async () => {
    if (!hostRoom?.token || nativeStarting) return;
    setNotice(null);
    setNativeStarting(true);
    try {
      const status = await api.getCaptureStatus();
      setNativeCapture(status);
      if (status.streaming) {
        hostMeetRef.current?.announceScreenShare(true, inputReady);
        return;
      }
      if (status.capture_ready) {
        sharerRef.current?.stop();
        sharerRef.current = null;
        const started = await api.startCapture({
          display_id: status.active_display_id || status.displays[0]?.id || 'display-0',
          target_fps: 60,
          bitrate_kbps: 20000,
          codec: 'auto',
          audio_enabled: true,
          exclude_self_audio: true,
          allow_test_pattern: status.display_server === 'headless',
        });
        setNativeCapture(started);
        if (started.streaming) {
          hostMeetRef.current?.announceScreenShare(true, inputReady);
          return;
        }
      }
    } catch (err) {
      // If native capture fails (or Wayland portal picker wasn't available), fall back to browser picker when supported.
      if (typeof navigator.mediaDevices?.getDisplayMedia !== 'function') {
        setNotice(err instanceof Error ? err.message : 'Unable to start screen capture');
        return;
      }
    } finally {
      setNativeStarting(false);
    }
    if (typeof navigator.mediaDevices?.getDisplayMedia === 'function') {
      await startHostBrowserShare();
    }
  }, [hostRoom?.token, nativeStarting, startHostBrowserShare, inputReady]);

  const stopHostScreenShare = useCallback((announce = true) => {
    sharerRef.current?.stop();
    sharerRef.current = null;
    void api
      .stopCapture()
      .then((next) => setNativeCapture(next))
      .catch(() => {});
    if (announce) {
      hostMeetRef.current?.announceScreenShare(false, false);
    }
  }, []);

  // Joined member (B) screen-share lifecycle: uses local Desktop App native
  // publisher (/api/local/share/start) so macOS WKWebView, Linux, and Windows
  // share hardware-encoded video + support bidirectional remote control! Falls
  // back cleanly to browser getDisplayMedia for pure browser guests.
  const startPeerBrowserShare = useCallback(async () => {
    if (!viewerRoomId || !viewerParticipantId || !viewerToken) return;
    setNotice(null);
    peerSharerRef.current?.stop();
    const sharer = new TailAssistHostSharer({
      roomId: viewerRoomId,
      token: viewerToken,
      publisherId: `${PEER_SCREEN_PUBLISHER_PREFIX}${viewerParticipantId}`,
      onStateChange: (next) => {
        setPeerBrowserShareState(next);
        if (!next.active && !next.connecting) {
          rtcRef.current?.announceScreenShare(false, false);
        }
      },
      onLocalStream: setPeerPreviewStream,
    });
    peerSharerRef.current = sharer;
    const ok = await sharer.start();
    if (ok) {
      rtcRef.current?.announceScreenShare(true, false);
    }
  }, [viewerRoomId, viewerParticipantId, viewerToken]);

  const startPeerScreenShare = useCallback(async () => {
    if (!viewerRoomId || !viewerParticipantId || !viewerToken || peerShareStarting) return;
    setNotice(null);
    setPeerShareStarting(true);
    try {
      let localStatus = localDaemonStatus;
      if (!localStatus) {
        try {
          localStatus = await api.getLocalShareStatus();
          setLocalDaemonStatus(localStatus);
        } catch {
          localStatus = null;
        }
      }
      if (localStatus?.capture_ready) {
        peerSharerRef.current?.stop();
        peerSharerRef.current = null;
        const started = await api.startLocalShare({
          proxy_prefix: getApiBasePath(),
          room_id: viewerRoomId,
          participant_id: viewerParticipantId,
          token: viewerToken,
          display_id: localStatus.displays?.[0]?.id || 'display-0',
          target_fps: 60,
          audio_enabled: true,
        });
        setLocalDaemonStatus(started);
        if (started.active) {
          rtcRef.current?.announceScreenShare(true, Boolean(started.input_ready));
          return;
        }
      }
    } catch (err) {
      if (typeof navigator.mediaDevices?.getDisplayMedia !== 'function') {
        setNotice(err instanceof Error ? err.message : 'Unable to start screen sharing');
        return;
      }
    } finally {
      setPeerShareStarting(false);
    }
    if (typeof navigator.mediaDevices?.getDisplayMedia === 'function') {
      await startPeerBrowserShare();
    } else {
      setNotice(
        'Screen sharing requires the TailAssist Desktop App or a browser supporting screen capture.',
      );
    }
  }, [
    viewerRoomId,
    viewerParticipantId,
    viewerToken,
    peerShareStarting,
    localDaemonStatus,
    startPeerBrowserShare,
  ]);

  const stopPeerScreenShare = useCallback((announce = true) => {
    peerSharerRef.current?.stop();
    peerSharerRef.current = null;
    setPeerPreviewStream(null);
    if (localInputWsRef.current) {
      try {
        localInputWsRef.current.close();
      } catch {
        // ignore
      }
      localInputWsRef.current = null;
    }
    void api
      .stopLocalShare()
      .then((next) => setLocalDaemonStatus(next))
      .catch(() => {});
    void api.releaseLocalInput().catch(() => {});
    void api.clearLocalOverlay().catch(() => {});
    void api.setLocalOverlayHUD({ active: false }).catch(() => {});
    setControlRequests([]);
    if (announce) {
      rtcRef.current?.announceScreenShare(false, false);
    }
  }, []);

  const isHostSharingLocal = shareState.active || Boolean(nativeCapture?.streaming);
  const isPeerSharingLocal = Boolean(localDaemonStatus?.active) || peerBrowserShareState.active;
  const isSharingScreen = isHost ? isHostSharingLocal : isPeerSharingLocal;
  isPeerSharingLocalRef.current = isPeerSharingLocal;

  const handleStartMyScreenShare = useCallback(async () => {
    if (isHost) {
      await startHostScreenShare();
    } else {
      await startPeerScreenShare();
    }
  }, [isHost, startHostScreenShare, startPeerScreenShare]);

  const handleStopMyScreenShare = useCallback(
    (announce = true) => {
      if (isHost) {
        stopHostScreenShare(announce);
      } else {
        stopPeerScreenShare(announce);
      }
    },
    [isHost, stopHostScreenShare, stopPeerScreenShare],
  );

  // Probe local Desktop App daemon on mount for joined members so native capture
  // & bidirectional remote control work seamlessly inside macOS/Linux/Windows apps.
  useEffect(() => {
    if (isHost) return;
    let cancelled = false;
    const pollLocalDaemon = async () => {
      try {
        const st = await api.getLocalShareStatus();
        if (!cancelled) setLocalDaemonStatus(st);
      } catch {
        // Pure browser guest without local Desktop App daemon
      }
    };
    void pollLocalDaemon();
    const timer = window.setInterval(() => {
      if (isPeerSharingLocalRef.current) {
        void pollLocalDaemon();
      }
    }, 3500);
    return () => {
      cancelled = true;
      window.clearInterval(timer);
    };
  }, [isHost]);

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
      peerSharerRef.current?.stop();
      peerSharerRef.current = null;
      if (localInputWsRef.current) {
        try {
          localInputWsRef.current.close();
        } catch {
          // ignore
        }
        localInputWsRef.current = null;
      }
      if (isPeerSharingLocalRef.current) {
        void api.stopLocalShare().catch(() => {});
        void api.releaseLocalInput().catch(() => {});
      }
    };
  }, []);

  const localSharePreviewStream = isHost ? hostPreviewStream : peerPreviewStream;
  useEffect(() => {
    const el = hostVideoRef.current;
    if (!el) return;
    el.srcObject = localSharePreviewStream;
    if (localSharePreviewStream) {
      void el.play().catch(() => {});
    }
  }, [localSharePreviewStream]);

  // Sync audioMuted toggle onto the remote screen <video> element.
  useEffect(() => {
    const el = remoteVideoRef.current;
    if (!el) return;
    el.muted = audioMuted;
    if (!audioMuted && el.paused) {
      void el.play().catch(() => {});
    }
  }, [audioMuted]);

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

  // Collaborative live screen annotation, laser pointer & dual virtual remote cursors
  const annotationStoreRef = useRef<AnnotationStore>(new AnnotationStore());
  const remoteCursorsRef = useRef<Map<string, LiveRemoteCursor>>(new Map());
  const canvasRedrawRef = useRef<(() => void) | null>(null);
  const dualCursorTimerRef = useRef<number | null>(null);
  const roomMembersRef = useRef<MeetParticipant[]>([]);
  const [annotationRevision, setAnnotationRevision] = useState(0);
  const [annotationTool, setAnnotationTool] = useState<AnnotationTool>('off');
  const [annotationColorIdx, setAnnotationColorIdx] = useState(0);
  const annotationColor = ANNOTATION_PALETTE[annotationColorIdx % ANNOTATION_PALETTE.length];

  useEffect(() => {
    return () => {
      if (dualCursorTimerRef.current !== null) {
        window.clearTimeout(dualCursorTimerRef.current);
        dualCursorTimerRef.current = null;
      }
    };
  }, []);

  const applyIncomingAnnotation = useCallback(
    (ev: AnnotationEvent) => {
      annotationStoreRef.current.applyEvent(ev);
      setAnnotationRevision((r) => r + 1);
      if (!isHost && isPeerSharingLocalRef.current) {
        void api.sendLocalOverlayAnnotation(ev).catch(() => {});
      }
    },
    [isHost],
  );

  const handleEmitAnnotation = useCallback(
    (ev: AnnotationEvent) => {
      if (ev.kind === 'stroke_start' || ev.kind === 'undo' || ev.kind === 'clear') {
        setAnnotationRevision((r) => r + 1);
      }
      if (!isHost && isPeerSharingLocalRef.current) {
        void api
          .sendLocalOverlayAnnotation({
            ...ev,
            actor_id: myActorId || 'member',
            actor_name: viewerSession?.displayName || 'Member',
            color: ev.color || annotationColor,
          })
          .catch(() => {});
      }
      const target = isHost ? hostMeetRef.current : rtcRef.current;
      target?.sendAnnotation(ev);
    },
    [isHost, myActorId, viewerSession?.displayName, annotationColor],
  );

  const handleIncomingRemoteCursor = useCallback(
    (ev: RemoteCursorEvent) => {
      if (!ev.actor_id) return;
      if (ev.visible === false || !ev.dual_mode) {
        remoteCursorsRef.current.delete(ev.actor_id);
      } else {
        remoteCursorsRef.current.set(ev.actor_id, {
          ...ev,
          receivedAtMs: Date.now(),
        });
      }
      // Redraw canvas imperatively without re-rendering the full SessionWorkspace tree.
      canvasRedrawRef.current?.();

      if (ev.actor_id === myActorId) {
        if (ev.visible !== false && ev.dual_mode) {
          setDualCursorActive((prev) => (prev ? prev : true));
          if (dualCursorTimerRef.current !== null) {
            window.clearTimeout(dualCursorTimerRef.current);
          }
          dualCursorTimerRef.current = window.setTimeout(() => {
            setDualCursorActive(false);
            dualCursorTimerRef.current = null;
          }, 1500);
        } else {
          if (dualCursorTimerRef.current !== null) {
            window.clearTimeout(dualCursorTimerRef.current);
            dualCursorTimerRef.current = null;
          }
          setDualCursorActive((prev) => (prev ? false : prev));
        }
      }
    },
    [myActorId],
  );

  const handleIncomingPeerScreenStream = useCallback(
    (sharerId: string, stream: MediaStream | null) => {
      setPeerScreenStreams((prev) => {
        if (!stream) {
          if (!(sharerId in prev)) return prev;
          const next = { ...prev };
          delete next[sharerId];
          return next;
        }
        return { ...prev, [sharerId]: stream };
      });
    },
    [],
  );

  const handleIncomingControlRequest = useCallback(
    (req: { senderId: string; senderName: string; targetId: string }) => {
      setControlRequests((prev) =>
        prev.some((r) => r.participantId === req.senderId)
          ? prev
          : [...prev, { participantId: req.senderId, displayName: req.senderName }],
      );
    },
    [],
  );

  const handleIncomingPeerInput = useCallback(
    (senderId: string, ev: InputEvent, senderName?: string) => {
      if (!isPeerSharingLocalRef.current) return;
      if (ev.kind !== 'release_all' && !myGrantedControllersRef.current.includes(senderId)) {
        return;
      }
      const ws = localInputWsRef.current;
      if (ws && ws.readyState === WebSocket.OPEN) {
        const resolvedName =
          senderName ||
          roomMembersRef.current.find((m) => m.id === senderId)?.display_name ||
          senderId;
        ws.send(
          JSON.stringify({
            ...ev,
            actor_id: senderId,
            actor_name: resolvedName,
            color: defaultActorColor(senderId),
          }),
        );
      }
    },
    [],
  );

  // Host Meet + bidirectional Screen/Control WebRTC peer (p_host_meet) so Host can
  // hear/see all members, view ANY member's shared screen, and control their computer.
  const hostRoomId = hostRoom?.id ?? '';
  const hostRoomToken = hostRoom?.token ?? '';
  useEffect(() => {
    if (!isHost || !hostRoomId || !hostRoomToken) return;
    const meetClient = new TailAssistWebRTC({
      roomId: hostRoomId,
      participantId: HOST_MEET_PEER_ID,
      token: hostRoomToken,
      recvScreen: false,
      onSnapshot: setHostMeetSnap,
      onMeetStreams: setMeetPeers,
      onMeetLocalChange: setMeetLocal,
      onPeerScreenStream: handleIncomingPeerScreenStream,
      onRoomState: setRoomState,
      onRoomClosed: (reason) => {
        setRoomClosedState((prev) => prev ?? { reason, secondsLeft: 3 });
      },
      onPeerControlRequest: handleIncomingControlRequest,
      onAnnotation: applyIncomingAnnotation,
      onRemoteCursor: handleIncomingRemoteCursor,
      onCursorShape: setRemoteCursorShape,
    });
    hostMeetRef.current = meetClient;
    meetClient.connect();
    return () => {
      meetClient.disconnect();
      hostMeetRef.current = null;
      setHostMeetSnap(INITIAL_RTC);
      setMeetPeers([]);
      setPeerScreenStreams({});
      setMeetLocal(INITIAL_MEET_LOCAL);
    };
  }, [
    isHost,
    hostRoomId,
    hostRoomToken,
    applyIncomingAnnotation,
    handleIncomingRemoteCursor,
    handleIncomingPeerScreenStream,
    handleIncomingControlRequest,
  ]);

  const handleToggleMeetMic = () => {
    const target = isHost ? hostMeetRef.current : rtcRef.current;
    void target?.toggleMeetMic();
  };

  const [noiseMode, setNoiseMode] = useState<NoiseSuppressionMode>(() =>
    loadNoiseSuppressionMode(),
  );
  const [cleanIncomingVoice, setCleanIncomingVoice] = useState<boolean>(() =>
    loadIncomingDenoiseEnabled(),
  );
  const [speakerDeviceId, setSpeakerDeviceId] = useState<string>(
    () => loadPreferredDevices().speakerDeviceId,
  );
  const [pttEnabled, setPttEnabled] = useState<boolean>(() => loadPttEnabled());
  const [pttActive, setPttActive] = useState(false);
  const [shortcutsOpen, setShortcutsOpen] = useState(false);

  const handleTogglePtt = useCallback(() => {
    setPttEnabled((prev) => {
      const next = !prev;
      savePttEnabled(next);
      if (next) {
        // Silence open mic immediately when entering Push-to-Talk mode.
        const target = isHost ? hostMeetRef.current : rtcRef.current;
        void target?.setMeetMicTransmitting(false);
        setPttActive(false);
      }
      return next;
    });
  }, [isHost]);

  const handlePttPressChange = useCallback(
    (pressed: boolean) => {
      setPttActive(pressed);
      const target = isHost ? hostMeetRef.current : rtcRef.current;
      void target?.setMeetMicTransmitting(pressed);
    },
    [isHost],
  );

  // Stage layout: defaults to Meet Avatar Grid ('grid') for meetings, or straight
  // to 'screen' for Direct Remote Access of one of your own devices.
  const [stageView, setStageView] = useState<StageViewMode>(() =>
    isDirectRemote ? 'screen' : 'grid',
  );
  const [pinnedMeetId, setPinnedMeetId] = useState<string | null>(null);

  const pendingGuests = useMemo(
    () => (hostRoom?.participants ?? []).filter((p) => p.approval_state === 'pending_approval'),
    [hostRoom?.participants],
  );
  const approvedGuests = useMemo(
    () =>
      (hostRoom?.participants ?? []).filter(
        (p) => p.role !== 'host' && p.approval_state === 'approved',
      ),
    [hostRoom?.participants],
  );

  // Authoritative unified room member list (Host + all approved peers).
  const roomMembers = useMemo<MeetParticipant[]>(() => {
    if (roomState?.members && roomState.members.length > 0) {
      return roomState.members;
    }
    if (isHost && hostRoom) {
      return hostRoom.participants
        .filter((p) => p.approval_state === 'approved')
        .map((p) => ({
          id: p.id,
          display_name: p.display_name || (p.role === 'host' ? hostRoom.host_name : p.id),
          role: p.role,
        }));
    }
    const list: MeetParticipant[] = [];
    if (myActorId) {
      list.push({
        id: myActorId,
        display_name: viewerSession?.displayName || 'You',
        role: 'peer',
      });
    }
    return list;
  }, [roomState?.members, isHost, hostRoom, myActorId, viewerSession?.displayName]);
  roomMembersRef.current = roomMembers;

  const activeSharerId =
    roomState?.active_sharer_id ||
    (isHost && isHostSharingLocal ? 'p_host' : !isHost && isPeerSharingLocal ? myActorId : '');
  const isMeSharing = Boolean(activeSharerId && activeSharerId === myActorId) || isSharingScreen;
  const isSomeoneElseSharing = Boolean(activeSharerId && activeSharerId !== myActorId);
  const activeSharerName = useMemo(() => {
    if (!activeSharerId) return '';
    if (roomState?.active_sharer_name) return roomState.active_sharer_name;
    const match = roomMembers.find((m) => m.id === activeSharerId);
    if (match?.display_name) return match.display_name;
    return activeSharerId === 'p_host' ? (hostRoom?.host_name ?? 'Host') : activeSharerId;
  }, [activeSharerId, roomState?.active_sharer_name, roomMembers, hostRoom?.host_name]);

  const activeSharerCanControl = useMemo(() => {
    if (!activeSharerId) return false;
    if (activeSharerId === myActorId) {
      return isHost
        ? inputReady
        : Boolean(localDaemonStatus?.active && localDaemonStatus?.input_ready);
    }
    return Boolean(roomState?.active_sharer_can_control);
  }, [
    activeSharerId,
    myActorId,
    isHost,
    inputReady,
    localDaemonStatus?.active,
    localDaemonStatus?.input_ready,
    roomState?.active_sharer_can_control,
  ]);

  const activeSharerGrants = useMemo<string[]>(() => {
    if (!activeSharerId) return [];
    const fromState = roomState?.control_grants?.[activeSharerId] ?? [];
    if (activeSharerId === 'p_host' && isHost) {
      const merged = new Set(fromState);
      for (const g of approvedGuests) {
        if (g.input_granted) merged.add(g.id);
      }
      return Array.from(merged);
    }
    return fromState;
  }, [activeSharerId, roomState?.control_grants, isHost, approvedGuests]);

  const myGrantedControllers = isMeSharing ? activeSharerGrants : [];
  myGrantedControllersRef.current = myGrantedControllers;
  const otherMembers = useMemo(
    () => roomMembers.filter((m) => m.id !== myActorId),
    [roomMembers, myActorId],
  );
  const myCanBeControlled = isHost
    ? inputReady
    : Boolean(localDaemonStatus?.active && localDaemonStatus?.input_ready);

  const activeRtcClient = isHost ? hostMeetRef.current : rtcRef.current;
  const activeRtcConnected = isHost
    ? hostMeetSnap.connectionState === 'connected'
    : rtcSnap.connectionState === 'connected';

  // True when ANOTHER member is actively sharing AND has explicitly granted control to us!
  const canControl =
    isSomeoneElseSharing &&
    activeRtcConnected &&
    (activeSharerGrants.includes(myActorId) ||
      (!isHost && activeSharerId === 'p_host' && rtcSnap.inputGranted));

  const incomingScreenStream = useMemo<MediaStream | null>(() => {
    if (!isSomeoneElseSharing || !activeSharerId) return null;
    if (activeSharerId === 'p_host') return hostRemoteStream;
    return peerScreenStreams[activeSharerId] ?? null;
  }, [isSomeoneElseSharing, activeSharerId, hostRemoteStream, peerScreenStreams]);

  // Attach whichever active incoming screen stream belongs to activeSharerId onto remoteVideoRef.
  useEffect(() => {
    const el = remoteVideoRef.current;
    if (!el) return;
    if (!incomingScreenStream) {
      el.srcObject = null;
      setRemoteVideoReady(false);
      return;
    }
    if (el.srcObject !== incomingScreenStream) {
      setRemoteVideoReady(false);
      el.srcObject = incomingScreenStream;
    }
    if (el.paused) {
      void el.play().catch(() => {});
    }
    if (el.videoWidth > 0) {
      setRemoteVideoReady(true);
    }
  }, [incomingScreenStream]);

  // Auto-switch stage between Meet Avatar Grid <-> Screen Stage whenever anyone starts/stops sharing,
  // and cleanly stop our own share if another member takes over presenting.
  const prevActiveSharerRef = useRef<string>('');
  useEffect(() => {
    const prev = prevActiveSharerRef.current;
    prevActiveSharerRef.current = activeSharerId;
    if (activeSharerId && activeSharerId !== prev) {
      setStageView('screen');
      setControlReqSent(false);
      if (activeSharerId !== myActorId && isSharingScreen) {
        handleStopMyScreenShare(false);
      }
    } else if (!activeSharerId && prev) {
      setStageView('grid');
      setRemoteVideoReady(false);
      setControlReqSent(false);
      setAnnotationTool('off');
      setControlRequests([]);
    }
  }, [activeSharerId, myActorId, isSharingScreen, handleStopMyScreenShare]);

  // Loopback HID injection WebSocket on joined Desktop App member (B):
  // ONLY opens while B is actively sharing AND has explicitly granted control to >= 1 member.
  // Automatically closes & calls ReleaseAll the instant control stops, share stops, or member leaves.
  const shouldOpenLocalInputBridge =
    !isHost &&
    isPeerSharingLocal &&
    myGrantedControllers.length > 0 &&
    Boolean(localDaemonStatus?.input_ready);

  useEffect(() => {
    if (!shouldOpenLocalInputBridge) {
      if (localInputWsRef.current) {
        try {
          localInputWsRef.current.close();
        } catch {
          // ignore
        }
        localInputWsRef.current = null;
        void api.releaseLocalInput().catch(() => {});
      }
      return;
    }
    const ws = new WebSocket(api.localInputWebSocketURL());
    ws.onmessage = (event) => {
      try {
        const cursor = JSON.parse(String(event.data)) as RemoteCursorEvent;
        if (cursor?.actor_id) {
          rtcRef.current?.sendControl({ kind: 'remote_cursor', cursor });
        }
      } catch {
        // ignore non-JSON messages
      }
    };
    localInputWsRef.current = ws;
    return () => {
      if (localInputWsRef.current === ws) {
        localInputWsRef.current = null;
      }
      try {
        ws.close();
      } catch {
        // ignore
      }
      void api.releaseLocalInput().catch(() => {});
    };
  }, [shouldOpenLocalInputBridge]);

  // Keep joined Desktop App member's native floating Remote Control HUD indicator synced.
  useEffect(() => {
    if (isHost || localDaemonStatus === null) return;
    const active = isPeerSharingLocal && myGrantedControllers.length > 0;
    const controllers = myGrantedControllers.map((id) =>
      resolveParticipantLabel(id, roomMembersRef.current),
    );
    void api
      .setLocalOverlayHUD({
        active,
        controllers,
        direct_remote: false,
      })
      .catch(() => {});
    if (!isPeerSharingLocal) {
      void api.clearLocalOverlay().catch(() => {});
    }
  }, [isHost, localDaemonStatus, isPeerSharingLocal, myGrantedControllers]);

  // Zero-upload local WebM session recorder (video + mixed desktop & Meet audio)
  const recorderRef = useRef<SessionRecorder | null>(null);
  const [isRecording, setIsRecording] = useState(false);
  const [recordingSec, setRecordingSec] = useState(0);

  const finishRecordingDownload = useCallback(
    (result: RecordingResult | null) => {
      setIsRecording(false);
      setRecordingSec(0);
      if (!result || result.sizeBytes === 0) return;
      triggerRecordingDownload(result);
      setNotice(
        t('record.saved', {
          filename: result.filename,
          size: formatSize(result.sizeBytes),
        }),
      );
    },
    [t],
  );

  const handleToggleRecording = useCallback(async () => {
    if (isRecording && recorderRef.current) {
      const result = await recorderRef.current.stop();
      recorderRef.current = null;
      finishRecordingDownload(result);
      return;
    }

    if (!isSessionRecordingSupported()) {
      setNotice(t('record.unsupported'));
      return;
    }

    const screenStream = isSomeoneElseSharing ? incomingScreenStream : localSharePreviewStream;
    if (!screenStream || screenStream.getVideoTracks().length === 0) {
      setNotice(t('record.noVideo'));
      return;
    }

    const recorder = new SessionRecorder();
    recorderRef.current = recorder;
    try {
      recorder.start({
        videoStream: screenStream,
        extraAudioStreams: [meetLocal.localStream, ...meetPeers.map((p) => p.stream)],
        roomTitle: isHost ? hostRoom?.title : 'remote-session',
        onTick: setRecordingSec,
        onAutoStop: (res) => {
          recorderRef.current = null;
          finishRecordingDownload(res);
        },
      });
      setIsRecording(true);
      setNotice(null);
    } catch (err) {
      recorderRef.current = null;
      setNotice(err instanceof Error ? err.message : t('record.unsupported'));
    }
  }, [
    isRecording,
    isHost,
    isSomeoneElseSharing,
    incomingScreenStream,
    localSharePreviewStream,
    hostRoom?.title,
    meetLocal.localStream,
    meetPeers,
    finishRecordingDownload,
    t,
  ]);

  useEffect(() => {
    return () => {
      if (recorderRef.current?.isRecording()) {
        void recorderRef.current.stop();
        recorderRef.current = null;
      }
    };
  }, []);

  // Always render EVERY active room member as a Meet avatar tile (Discord / Google Meet style),
  // even when mic & camera are muted, upgrading smoothly to live camera video when enabled.
  const stageParticipants = useMemo<MeetStageParticipant[]>(() => {
    const list: MeetStageParticipant[] = [];
    const seen = new Set<string>();

    const selfLabel = isHost ? hostRoom?.host_name || 'Host' : viewerSession?.displayName || 'You';
    const selfId = myActorId || 'self';
    list.push({
      id: selfId,
      label: selfLabel,
      stream: meetLocal.localStream,
      hasVideo: meetLocal.camOn,
      hasAudio: meetLocal.micOn,
      isSelf: true,
      isHost,
      isSharing: activeSharerId === selfId,
    });
    seen.add(selfId);

    const hasAuthoritativeMedia = Boolean(roomState?.members && roomState.members.length > 0);
    for (const member of roomMembers) {
      if (seen.has(member.id)) continue;
      seen.add(member.id);
      const streamEntry = meetPeers.find(
        (p) => p.peerId === member.id || (member.id === 'p_host' && p.peerId === HOST_MEET_PEER_ID),
      );
      const camExplicitlyOff = hasAuthoritativeMedia && member.cam_on === false;
      list.push({
        id: member.id,
        label: member.display_name || resolveParticipantLabel(member.id, roomMembers),
        stream: streamEntry?.stream ?? null,
        hasVideo: !camExplicitlyOff && Boolean(streamEntry?.hasVideo),
        hasAudio: Boolean(member.mic_on) || Boolean(streamEntry?.hasAudio),
        isHost: member.id === 'p_host' || member.role === 'host',
        isSharing: activeSharerId === member.id,
      });
    }

    for (const peer of meetPeers) {
      const normalizedId = peer.peerId === HOST_MEET_PEER_ID ? 'p_host' : peer.peerId;
      if (seen.has(normalizedId)) continue;
      seen.add(normalizedId);
      list.push({
        id: normalizedId,
        label: resolveParticipantLabel(peer.peerId, roomMembers),
        stream: peer.stream,
        hasVideo: peer.hasVideo,
        hasAudio: peer.hasAudio,
        isHost: normalizedId === 'p_host',
        isSharing: activeSharerId === normalizedId,
      });
    }

    return list;
  }, [
    isHost,
    hostRoom?.host_name,
    viewerSession?.displayName,
    myActorId,
    meetLocal.micOn,
    meetLocal.camOn,
    meetLocal.localStream,
    roomState?.members,
    roomMembers,
    meetPeers,
    activeSharerId,
  ]);

  const handleTogglePin = useCallback((id: string) => {
    setPinnedMeetId((cur) => (cur === id ? null : id));
    setStageView('spotlight');
  }, []);

  const handleTakeScreenshot = useCallback(async () => {
    const videoEl = isSomeoneElseSharing ? remoteVideoRef.current : hostVideoRef.current;
    try {
      const res = await captureVideoScreenshot(
        videoEl,
        isHost ? hostRoom?.title : 'remote-session',
      );
      setNotice(
        t(res.copiedToClipboard ? 'shot.savedCopied' : 'shot.saved', {
          width: String(res.width),
          height: String(res.height),
        }),
      );
    } catch {
      setNotice(t('shot.noVideo'));
    }
  }, [isHost, isSomeoneElseSharing, hostRoom?.title, t]);

  const handleQualityOverrideChange = useCallback((profile: string) => {
    rtcRef.current?.requestQualityOverride(profile);
  }, []);

  // Push-to-Talk (Spacebar hold) + Safe Session Keyboard Shortcuts (`?` cheat sheet).
  // Automatically pauses whenever typing in inputs or when remote HID control is active.
  const remoteControlKeyCapture = canControl && stageView === 'screen' && annotationTool === 'off';

  useEffect(() => {
    const modalOpen = shortcutsOpen || qrOpen;
    const onKeyDown = (event: KeyboardEvent) => {
      if (
        shouldHandlePttKey(event, 'down', {
          pttEnabled,
          remoteControlActive: remoteControlKeyCapture,
          modalOpen,
        })
      ) {
        event.preventDefault();
        handlePttPressChange(true);
        return;
      }

      const action = resolveSessionShortcut(event, {
        remoteControlActive: remoteControlKeyCapture,
        modalOpen,
        isHost,
      });
      if (!action) return;
      event.preventDefault();

      switch (action) {
        case 'toggle_mic': {
          const target = isHost ? hostMeetRef.current : rtcRef.current;
          void target?.toggleMeetMic();
          break;
        }
        case 'toggle_cam': {
          const target = isHost ? hostMeetRef.current : rtcRef.current;
          void target?.toggleMeetCam();
          break;
        }
        case 'toggle_laser':
          setStageView('screen');
          setAnnotationTool((cur) => (cur === 'laser' ? 'off' : 'laser'));
          break;
        case 'toggle_pen':
          setStageView('screen');
          setAnnotationTool((cur) => (cur === 'pen' ? 'off' : 'pen'));
          break;
        case 'toggle_record':
          void handleToggleRecording();
          break;
        case 'screenshot':
          void handleTakeScreenshot();
          break;
        case 'stage_screen':
          setStageView('screen');
          break;
        case 'stage_grid':
          setStageView('grid');
          break;
        case 'stage_spotlight':
          setStageView('spotlight');
          break;
        case 'toggle_hud':
          if (!isHost) setHudVisible((v) => !v);
          break;
        case 'toggle_fullscreen': {
          const el = stageRef.current;
          if (!el) break;
          if (document.fullscreenElement) {
            void document.exitFullscreen().catch(() => {});
          } else {
            void el.requestFullscreen?.().catch(() => {});
          }
          break;
        }
        case 'toggle_help':
          setShortcutsOpen((v) => !v);
          break;
        case 'escape':
          if (shortcutsOpen) setShortcutsOpen(false);
          else if (qrOpen) setQrOpen(false);
          else if (annotationTool !== 'off') setAnnotationTool('off');
          break;
      }
    };

    const onKeyUp = (event: KeyboardEvent) => {
      if (
        shouldHandlePttKey(event, 'up', {
          pttEnabled,
          remoteControlActive: remoteControlKeyCapture,
          modalOpen,
        })
      ) {
        event.preventDefault();
        handlePttPressChange(false);
      }
    };

    const onBlur = () => {
      if (pttEnabled) {
        handlePttPressChange(false);
      }
    };

    window.addEventListener('keydown', onKeyDown);
    window.addEventListener('keyup', onKeyUp);
    window.addEventListener('blur', onBlur);
    return () => {
      window.removeEventListener('keydown', onKeyDown);
      window.removeEventListener('keyup', onKeyUp);
      window.removeEventListener('blur', onBlur);
    };
  }, [
    isHost,
    pttEnabled,
    remoteControlKeyCapture,
    shortcutsOpen,
    qrOpen,
    annotationTool,
    handlePttPressChange,
    handleToggleRecording,
    handleTakeScreenshot,
  ]);

  const handleUndoAnnotation = useCallback(() => {
    const actorId = isHost ? 'p_host' : viewerSession?.participantId || 'viewer';
    const ev: AnnotationEvent = { kind: 'undo', actor_id: actorId };
    annotationStoreRef.current.applyEvent(ev);
    setAnnotationRevision((r) => r + 1);
    handleEmitAnnotation({ kind: 'undo' });
  }, [isHost, viewerSession?.participantId, handleEmitAnnotation]);

  const handleClearAnnotations = useCallback(() => {
    const ev: AnnotationEvent = { kind: 'clear' };
    annotationStoreRef.current.applyEvent(ev);
    setAnnotationRevision((r) => r + 1);
    handleEmitAnnotation(ev);
  }, [handleEmitAnnotation]);

  // Reset annotations & default stage view when switching rooms.
  useEffect(() => {
    if (!activeRoomId) return;
    annotationStoreRef.current.applyEvent({ kind: 'clear' });
    remoteCursorsRef.current.clear();
    setAnnotationRevision((r) => r + 1);
    setAnnotationTool('off');
    setDualCursorActive(false);
    setInAppHudHidden(false);
    setStageView(isDirectRemote ? 'screen' : 'grid');
    setPinnedMeetId(null);
    setRoomState(null);
    setPeerScreenStreams({});
    setHostRemoteStream(null);
  }, [activeRoomId, isDirectRemote]);

  // Route remote screen <video> audio to selected speaker when setSinkId is supported.
  useEffect(() => {
    void applyAudioSinkId(remoteVideoRef.current, speakerDeviceId);
  }, [speakerDeviceId]);

  const handleMicDeviceChange = (deviceId: string) => {
    const target = isHost ? hostMeetRef.current : rtcRef.current;
    void target?.setMicDevice(deviceId);
  };

  const handleCamDeviceChange = (deviceId: string) => {
    const target = isHost ? hostMeetRef.current : rtcRef.current;
    void target?.setCamDevice(deviceId);
  };

  const handleNoiseModeChange = (mode: NoiseSuppressionMode) => {
    setNoiseMode(mode);
    const target = isHost ? hostMeetRef.current : rtcRef.current;
    if (!target) return;
    void target.setNoiseSuppressionMode(mode).then((actual) => {
      if (actual && actual !== mode) {
        setNoiseMode(actual);
      }
    });
  };

  const handleToggleCleanIncoming = () => {
    setCleanIncomingVoice((prev) => {
      const next = !prev;
      saveIncomingDenoiseEnabled(next);
      return next;
    });
  };

  const handleToggleMeetCam = () => {
    const target = isHost ? hostMeetRef.current : rtcRef.current;
    void target?.toggleMeetCam();
  };

  const handleLeaveMeet = () => {
    const target = isHost ? hostMeetRef.current : rtcRef.current;
    void target?.leaveMeetMedia();
  };

  const anyControlGranted = myGrantedControllers.length > 0;
  const autoClipboardActive = canControl || anyControlGranted;
  autoClipboardActiveRef.current = autoClipboardActive;
  const hasLocalDaemon = !isHost && localDaemonStatus !== null;
  const hasLocalDaemonRef = useRef(hasLocalDaemon);
  hasLocalDaemonRef.current = hasLocalDaemon;
  // False on Linux Wayland where out-of-window wl-paste/wl-copy calls spawn
  // transient GNOME dock windows; we use the focused window's Web Clipboard API there instead.
  const localClipboardPollSafeRef = useRef<boolean | null>(null);

  // Automatic silent OS clipboard sync when remote control is active (AnyDesk / TeamViewer style).
  // Never pollutes Chat; disabled automatically whenever no remote control is active.
  const handleIncomingAutoClipboard = useCallback(
    async (ev: ClipboardEvent) => {
      if (!autoClipboardActiveRef.current) return;
      if (ev.origin_peer_id === myActorId || ev.sensitive) return;
      const decoded = decodeUTF8Base64(ev.content_base64);
      if (!decoded) return;
      const hash = ev.sha256 || (await computeTextSHA256(decoded));
      if (hash === lastClipboardHashRef.current) return;
      lastClipboardHashRef.current = hash;
      try {
        // Prefer the window's native Web Clipboard API first (zero subprocesses / zero dock icons).
        if (document.hasFocus() && navigator.clipboard?.writeText) {
          await navigator.clipboard.writeText(decoded);
          return;
        }
      } catch {
        // Fall through to local daemon write on platforms where background CLI writes are safe.
      }
      try {
        if (hasLocalDaemonRef.current && localClipboardPollSafeRef.current !== false) {
          const res = await api.writeLocalClipboard(decoded, ev.mime_type || 'text/plain');
          if (res.poll_safe === false) {
            localClipboardPollSafeRef.current = false;
          }
        } else if (navigator.clipboard?.writeText) {
          await navigator.clipboard.writeText(decoded);
        }
      } catch {
        // Ignore silently when unfocused or denied.
      }
    },
    [myActorId],
  );

  // Watch joined user's OS clipboard while remote control is active and push changes automatically.
  // On macOS / Windows / Linux X11, polls the local daemon safely; on Linux Wayland, avoids
  // background `wl-paste` polling completely (preventing GNOME dock flicker & lag) and syncs
  // cleanly via the focused window's `navigator.clipboard.readText()` on focus & Ctrl+V/Cmd+V.
  useEffect(() => {
    if (isHost || !autoClipboardActive || !viewerRoomId || !viewerParticipantId || !viewerToken) {
      return;
    }
    let cancelled = false;
    let pollTimer: number | null = null;

    const pushIfChanged = async (text: string, knownHash?: string) => {
      if (!text || cancelled) return;
      const hash = knownHash || (await computeTextSHA256(text));
      if (hash === lastClipboardHashRef.current || cancelled) return;
      lastClipboardHashRef.current = hash;
      const sent = await rtcRef.current?.sendClipboard(text);
      if (!sent && !cancelled) {
        await api
          .syncRoomClipboard(
            viewerRoomId,
            {
              room_id: viewerRoomId,
              origin_peer_id: viewerParticipantId,
              mime_type: 'text/plain',
              content_base64: encodeUTF8Base64(text),
              sensitive: false,
            },
            { participantId: viewerParticipantId, token: viewerToken },
          )
          .catch(() => {});
      }
    };

    const syncFromBrowserClipboard = async () => {
      if (cancelled || !document.hasFocus() || !navigator.clipboard?.readText) return;
      try {
        const txt = await navigator.clipboard.readText();
        if (txt) await pushIfChanged(txt);
      } catch {
        // Browser denied clipboard read; ignore silently.
      }
    };

    const pollDaemonClipboard = async () => {
      if (cancelled) return;
      if (hasLocalDaemonRef.current && localClipboardPollSafeRef.current !== false) {
        try {
          const res = await api.readLocalClipboard();
          if (res.poll_safe === false) {
            localClipboardPollSafeRef.current = false;
            if (pollTimer !== null) {
              window.clearInterval(pollTimer);
              pollTimer = null;
            }
            await syncFromBrowserClipboard();
            return;
          }
          localClipboardPollSafeRef.current = true;
          if (res.available && !res.sensitive && res.text) {
            await pushIfChanged(res.text, res.sha256);
          }
          return;
        } catch {
          // Fall through to browser clipboard check if focused.
        }
      }
      await syncFromBrowserClipboard();
    };

    const onWindowFocus = () => {
      void syncFromBrowserClipboard();
    };
    const onKeyDownSync = (ev: KeyboardEvent) => {
      if ((ev.ctrlKey || ev.metaKey) && ev.key.toLowerCase() === 'v') {
        void syncFromBrowserClipboard();
      }
    };

    void pollDaemonClipboard().then(() => {
      if (!cancelled && hasLocalDaemonRef.current && localClipboardPollSafeRef.current === true) {
        pollTimer = window.setInterval(() => void pollDaemonClipboard(), 1200);
      }
    });
    window.addEventListener('focus', onWindowFocus);
    window.addEventListener('keydown', onKeyDownSync, true);
    return () => {
      cancelled = true;
      if (pollTimer !== null) window.clearInterval(pollTimer);
      window.removeEventListener('focus', onWindowFocus);
      window.removeEventListener('keydown', onKeyDownSync, true);
    };
  }, [isHost, autoClipboardActive, viewerRoomId, viewerParticipantId, viewerToken]);

  // Viewer WebRTC + initial HTTP history sync (Chat & Files)
  useEffect(() => {
    if (!viewerRoomId || !viewerParticipantId || !viewerToken) return;
    setRemoteVideoReady(false);
    const auth = { participantId: viewerParticipantId, token: viewerToken };

    // Hydrate existing room chat and files immediately via room-scoped REST.
    void Promise.all([
      api
        .getRoomChat(viewerRoomId, auth)
        .then((res) => setMessages(res.messages ?? []))
        .catch(() => {}),
      api
        .listRoomTransfers(viewerRoomId, viewerParticipantId, viewerToken)
        .then((res) => setTransfers(res.transfers ?? []))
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
        setHostRemoteStream(stream);
      },
      onPeerScreenStream: handleIncomingPeerScreenStream,
      onRoomState: setRoomState,
      onRoomClosed: (reason) => {
        setRoomClosedState((prev) => prev ?? { reason, secondsLeft: 3 });
      },
      onPeerControlRequest: handleIncomingControlRequest,
      onPeerInput: handleIncomingPeerInput,
      onRemoteCursor: handleIncomingRemoteCursor,
      onCursorShape: setRemoteCursorShape,
      onChatMessage: (msg) => {
        setMessages((prev) => {
          if (prev.some((m) => m.message_id === msg.message_id)) return prev;
          if (drawerRef.current !== 'activity' && msg.sender_id !== viewerParticipantId) {
            setUnreadActivity((n) => n + 1);
          }
          return [...prev, msg];
        });
      },
      onClipboardEvent: (ev) => {
        void handleIncomingAutoClipboard(ev);
      },
      onFileTransfer: (tr) => {
        setTransfers((prev) => upsertTransfer(prev, tr));
        if (
          drawerRef.current !== 'activity' &&
          tr.sender_peer_id !== viewerParticipantId &&
          (tr.status === 'completed' || tr.status === 'offered')
        ) {
          setUnreadActivity((n) => n + 1);
        }
        if (tr.status === 'approved' && pendingViewerFilesRef.current.has(tr.id)) {
          void streamViewerApprovedFile(tr);
        }
      },
      onAnnotation: applyIncomingAnnotation,
    });
    rtcRef.current = client;
    client.connect();
    return () => {
      client.disconnect();
      rtcRef.current = null;
      setHostRemoteStream(null);
      setPeerScreenStreams({});
    };
  }, [
    viewerRoomId,
    viewerParticipantId,
    viewerToken,
    streamViewerApprovedFile,
    applyIncomingAnnotation,
    handleIncomingRemoteCursor,
    handleIncomingAutoClipboard,
    handleIncomingPeerScreenStream,
    handleIncomingControlRequest,
    handleIncomingPeerInput,
  ]);

  // Animated 3-second countdown & auto-exit when the Host closes the meeting or session.
  useEffect(() => {
    if (!roomClosedState) return;
    if (isPeerSharingLocalRef.current) {
      stopPeerScreenShare(false);
    }
    if (roomClosedState.secondsLeft <= 0) {
      if (onLeaveViewer) {
        onLeaveViewer();
      } else {
        onBackHome?.();
      }
      return;
    }
    const timer = window.setTimeout(() => {
      setRoomClosedState((curr) =>
        curr ? { ...curr, secondsLeft: Math.max(0, curr.secondsLeft - 1) } : null,
      );
    }, 1000);
    return () => window.clearTimeout(timer);
  }, [roomClosedState, onLeaveViewer, onBackHome, stopPeerScreenShare]);

  // Notify the room server cleanly if a joined member closes the browser tab or Desktop App window.
  useEffect(() => {
    if (isHost || !viewerRoomId || !viewerParticipantId || !viewerToken) return;
    const onPageHide = () => {
      const auth = { participantId: viewerParticipantId, token: viewerToken };
      if (viewerSession?.directRemote) {
        void api.directDisconnect(viewerRoomId, auth).catch(() => {});
      } else {
        void api.leaveRoom(viewerRoomId, auth).catch(() => {});
      }
    };
    window.addEventListener('pagehide', onPageHide);
    return () => window.removeEventListener('pagehide', onPageHide);
  }, [isHost, viewerRoomId, viewerParticipantId, viewerToken, viewerSession?.directRemote]);

  // Elapsed timer for in-app floating Remote Control Active indicator.
  useEffect(() => {
    if (!isMeSharing || !anyControlGranted) {
      setInAppHudSec(0);
      return;
    }
    const timer = window.setInterval(() => setInAppHudSec((s) => s + 1), 1000);
    return () => window.clearInterval(timer);
  }, [isMeSharing, anyControlGranted]);

  // Release held remote inputs whenever the controlling window loses focus.
  useEffect(() => {
    const onBlur = () => {
      if (canControl && activeSharerId && activeRtcClient) {
        activeRtcClient.sendPeerInput(activeSharerId, { kind: 'release_all' });
      }
    };
    window.addEventListener('blur', onBlur);
    return () => window.removeEventListener('blur', onBlur);
  }, [canControl, activeSharerId, activeRtcClient]);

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
          if (drawerRef.current !== 'activity' && msg.sender_id !== 'p_host') {
            setUnreadActivity((n) => n + 1);
          }
          return [...prev, msg];
        });
      }
    } else if (env.type === 'transfer_update') {
      const tr = env.payload as TransferRecord | undefined;
      if (tr?.id) {
        setTransfers((prev) => upsertTransfer(prev, tr));
        if (
          drawerRef.current !== 'activity' &&
          tr.sender_peer_id !== 'p_host' &&
          (tr.status === 'offered' || tr.status === 'completed')
        ) {
          setUnreadActivity((n) => n + 1);
        }
      }
    } else if (env.type === 'permission_update') {
      const payload = env.payload as
        | {
            control_requested?: boolean;
            participant_id?: string;
            display_name?: string;
            room_state?: RoomShareControlState;
          }
        | undefined;
      if (payload?.room_state) {
        setRoomState(payload.room_state);
      }
      if (payload?.control_requested && payload.participant_id) {
        const pid = payload.participant_id;
        const pname = payload.display_name || pid;
        setControlRequests((prev) =>
          prev.some((r) => r.participantId === pid)
            ? prev
            : [...prev, { participantId: pid, displayName: pname }],
        );
      }
    } else if (env.type === 'annotation') {
      const ev = env.payload as AnnotationEvent | undefined;
      if (ev?.kind) {
        applyIncomingAnnotation(ev);
      }
    } else if (env.type === 'peer_left') {
      const payload = env.payload as { participant?: { id?: string } } | undefined;
      const leftId = payload?.participant?.id;
      if (leftId) {
        setMeetPeers((prev) => prev.filter((p) => p.peerId !== leftId));
        setPeerScreenStreams((prev) => {
          if (!(leftId in prev)) return prev;
          const next = { ...prev };
          delete next[leftId];
          return next;
        });
        setControlRequests((prev) => prev.filter((r) => r.participantId !== leftId));
      }
      void onRoomsChanged?.();
    } else if (env.type === 'peer_joined') {
      void onRoomsChanged?.();
    }
  }, [isHost, hostSignal, activeRoomId, applyIncomingAnnotation, onRoomsChanged]);

  // Host initial hydration + live capture & input stats refresh.
  useEffect(() => {
    if (!isHost || !activeRoomId) return;
    const syncHostTools = async () => {
      try {
        const [chatRes, fileRes, statsRes, capRes] = await Promise.all([
          api.getRoomChat(activeRoomId),
          api.listTransfers(activeRoomId),
          api.getRoomStats(activeRoomId),
          api.getCaptureStatus(),
        ]);
        setMessages(chatRes.messages ?? []);
        setTransfers(fileRes.transfers ?? []);
        setRoomStats(statsRes);
        setNativeCapture(capRes);
      } catch {
        // ignore transient fetch failure
      }
    };
    void syncHostTools();
    const timer = window.setInterval(() => void syncHostTools(), 4000);
    return () => window.clearInterval(timer);
  }, [isHost, activeRoomId]);

  useEffect(() => {
    if (canControl) {
      setControlReqSent(false);
    }
  }, [canControl]);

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
    setBusyId(participantId);
    try {
      if (isHost && hostRoom) {
        await api.updatePermission(hostRoom.id, {
          participant_id: participantId,
          grant_input: nextGrant,
        });
        await onRoomsChanged?.();
      } else if (rtcRef.current) {
        rtcRef.current.setPeerControlGrant(participantId, nextGrant);
        if (!nextGrant) {
          void api.releaseLocalInput().catch(() => {});
        }
      }
      setControlRequests((prev) => prev.filter((r) => r.participantId !== participantId));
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
      if (isHost) {
        await api.panicRevoke();
        await onRoomsChanged?.();
      } else {
        for (const cid of myGrantedControllersRef.current) {
          rtcRef.current?.setPeerControlGrant(cid, false);
        }
        await api.releaseLocalInput().catch(() => {});
      }
      setControlRequests([]);
      setNotice('All remote input control immediately revoked.');
    } catch (err) {
      setNotice(err instanceof Error ? err.message : 'Panic cut failed');
    }
  }, [isHost, onRoomsChanged]);

  // Global panic-cut shortcut for BOTH Host and any sharing Member:
  // Ctrl+Alt+Shift+Backspace revokes all remote HID grants on this computer immediately.
  useEffect(() => {
    if (!isHost && !isMeSharing) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.ctrlKey && event.altKey && event.shiftKey && event.key === 'Backspace') {
        event.preventDefault();
        void handlePanicCut();
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [isHost, isMeSharing, handlePanicCut]);

  const handleEndSession = async () => {
    if (!hostRoom) return;
    stopHostScreenShare(true);
    try {
      await api.closeRoom(hostRoom.id);
      await onRoomsChanged?.();
      onBackHome?.();
    } catch (err) {
      setNotice(err instanceof Error ? err.message : 'Unable to end session');
    }
  };

  const handleLeaveSession = () => {
    if (isPeerSharingLocal) {
      stopPeerScreenShare(true);
    }
    if (viewerRoomId && viewerParticipantId && viewerToken) {
      const auth = { participantId: viewerParticipantId, token: viewerToken };
      if (viewerSession?.directRemote) {
        void api.directDisconnect(viewerRoomId, auth).catch(() => {});
      } else {
        void api.leaveRoom(viewerRoomId, auth).catch(() => {});
      }
    }
    onLeaveViewer?.();
  };

  const requirePin = hostRoom ? hostRoom.require_pin !== false : roomState?.require_pin !== false;

  const handleToggleRequirePin = async () => {
    if (!hostRoom || togglingPin) return;
    setTogglingPin(true);
    try {
      const next = !requirePin;
      await api.updateRoomSettings(hostRoom.id, { require_pin: next });
      await onRoomsChanged?.();
      setNotice(
        next
          ? 'Join code (6-digit PIN) is now required to join this meeting.'
          : 'Join code disabled — anyone with your invite link can request to join without a code.',
      );
    } catch (err) {
      setNotice(err instanceof Error ? err.message : 'Unable to update meeting join code setting');
    } finally {
      setTogglingPin(false);
    }
  };

  // Pending attachments for multi-line chat composer (via Attach button, clipboard paste, or drag-and-drop)
  const pendingAttachmentsRef = useRef<PendingChatAttachment[]>([]);
  pendingAttachmentsRef.current = pendingAttachments;
  useEffect(() => {
    return () => {
      for (const att of pendingAttachmentsRef.current) {
        if (att.previewUrl) URL.revokeObjectURL(att.previewUrl);
      }
    };
  }, []);

  const addPendingFiles = useCallback((files: FileList | File[]) => {
    const arr = Array.from(files);
    if (arr.length === 0) return;
    const stamped: PendingChatAttachment[] = arr.map((rawFile, idx) => {
      let file = rawFile;
      if (!file.name || file.name === 'image.png' || file.name === 'blob') {
        const ext = file.type?.split('/')[1]?.replace(/[^a-z0-9]/gi, '') || 'png';
        const stamp = new Date().toTimeString().slice(0, 8).replace(/:/g, '');
        file = new File([file], `pasted-media-${stamp}-${idx + 1}.${ext}`, {
          type: file.type || 'application/octet-stream',
        });
      }
      const isImage = /^image\/(png|jpe?g|gif|webp|avif)$/i.test(file.type);
      return {
        id: `att_${Date.now()}_${idx}_${Math.random().toString(36).slice(2, 7)}`,
        file,
        previewUrl: isImage ? URL.createObjectURL(file) : undefined,
      };
    });
    setPendingAttachments((prev) => [...prev, ...stamped]);
  }, []);

  const removePendingAttachment = useCallback((id: string) => {
    setPendingAttachments((prev) => {
      const target = prev.find((a) => a.id === id);
      if (target?.previewUrl) URL.revokeObjectURL(target.previewUrl);
      return prev.filter((a) => a.id !== id);
    });
  }, []);

  const handleChatPaste = useCallback(
    (e: React.ClipboardEvent<HTMLTextAreaElement>) => {
      const dt = e.clipboardData;
      if (!dt) return;
      const pastedFiles: File[] = [];
      if (dt.files && dt.files.length > 0) {
        for (const f of Array.from(dt.files)) {
          pastedFiles.push(f);
        }
      } else if (dt.items && dt.items.length > 0) {
        for (const item of Array.from(dt.items)) {
          if (item.kind === 'file') {
            const f = item.getAsFile();
            if (f) pastedFiles.push(f);
          }
        }
      }
      if (pastedFiles.length > 0) {
        e.preventDefault();
        addPendingFiles(pastedFiles);
        return;
      }

      // Auto-convert very long pasted text into a clean .md or .txt attachment (Slack/Discord/WhatsApp style)
      const pastedText = dt.getData('text/plain');
      if (pastedText) {
        const lineCount = pastedText.split(/\r?\n/).length;
        if (
          pastedText.length >= LONG_PASTE_CHAR_THRESHOLD ||
          lineCount >= LONG_PASTE_LINE_THRESHOLD
        ) {
          e.preventDefault();
          const isMd = looksLikeMarkdown(pastedText);
          const stamp = new Date().toTimeString().slice(0, 8).replace(/:/g, '');
          const fileName = isMd ? `pasted-note-${stamp}.md` : `pasted-text-${stamp}.txt`;
          const mime = isMd ? 'text/markdown' : 'text/plain';
          const file = new File([pastedText], fileName, { type: mime });
          setPendingAttachments((prev) => [
            ...prev,
            {
              id: `att_txt_${Date.now()}_${Math.random().toString(36).slice(2, 7)}`,
              file,
              convertedFromPaste: true,
              rawText: pastedText,
              lineCount,
            },
          ]);
        }
      }
    },
    [addPendingFiles],
  );

  // Auto-resize multi-line chat textarea cleanly up to 128px (5 lines) without overflowing the window.
  const resizeChatInput = useCallback((el: HTMLTextAreaElement | null) => {
    if (!el) return;
    el.style.height = 'auto';
    el.style.height = `${Math.min(128, Math.max(36, el.scrollHeight))}px`;
  }, []);

  const keepConvertedPasteAsInlineText = useCallback(
    (att: PendingChatAttachment) => {
      if (!att.rawText) return;
      const snippet = att.rawText.slice(0, 3900);
      setChatDraft((prev) => (prev ? `${prev}\n${snippet}` : snippet));
      removePendingAttachment(att.id);
      window.requestAnimationFrame(() => {
        if (chatInputRef.current) {
          resizeChatInput(chatInputRef.current);
          chatInputRef.current.focus();
        }
      });
    },
    [removePendingAttachment, resizeChatInput],
  );

  // Reliable bidirectional Chat + inline pasted/attached media submit
  const handleSendChat = async (e?: React.FormEvent) => {
    e?.preventDefault();
    const trimmed = chatDraft.trim();
    const attachments = pendingAttachmentsRef.current;
    if ((!trimmed && attachments.length === 0) || !activeRoomId || chatSending) return;
    setChatSending(true);
    try {
      if (trimmed) {
        if (isHost && hostRoom) {
          const sent = await api.sendRoomChat(hostRoom.id, {
            sender_id: 'p_host',
            sender_name: hostRoom.host_name,
            body: trimmed,
          });
          setMessages((prev) => upsertChat(prev, sent));
        } else if (viewerRoomId && viewerParticipantId && viewerToken) {
          const sent = await api.sendRoomChat(
            viewerRoomId,
            { body: trimmed },
            { participantId: viewerParticipantId, token: viewerToken },
          );
          setMessages((prev) => upsertChat(prev, sent));
        }
        setChatDraft('');
        if (chatInputRef.current) {
          chatInputRef.current.style.height = '36px';
        }
      }

      if (attachments.length > 0) {
        const filesToSend = attachments.map((a) => a.file);
        for (const att of attachments) {
          if (att.previewUrl) URL.revokeObjectURL(att.previewUrl);
        }
        setPendingAttachments([]);
        await handleFileUpload(filesToSend);
      }
    } catch (err) {
      setNotice(err instanceof Error ? err.message : 'Unable to send message');
    } finally {
      setChatSending(false);
    }
  };

  // Room-scoped resumable File Upload (Host & Viewer, click, paste, or drag-and-drop!)
  const handleFileUpload = async (
    input: FileList | File[] | DroppedFile[] | null,
    destination?: string,
  ) => {
    if (!input || input.length === 0 || !activeRoomId) return;
    const dropped: DroppedFile[] = Array.from(input as ArrayLike<File | DroppedFile>).map(
      (entry) => (entry instanceof File ? { file: entry, relativePath: '' } : entry),
    );
    const dest =
      destination && transferDestinations.includes(destination) ? destination : undefined;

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
            ...(dest ? { destination: dest as TransferDestination } : {}),
            ...(relativePath ? { relative_path: relativePath } : {}),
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
              ...(dest ? { destination: dest as TransferDestination } : {}),
              ...(relativePath ? { relative_path: relativePath } : {}),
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
    if (!e.dataTransfer.types.includes('Files')) return;
    setDrawer('activity');
    setUnreadActivity(0);
    const destination = dropDestination;
    void collectDroppedFiles(e.dataTransfer).then((dropped) => {
      if (dropped.length > 0) void handleFileUpload(dropped, destination);
    });
  };

  // Bidirectional HID sender: targets whichever member is currently sharing
  // their screen ("p_host" OR another Desktop App member "p_xxx").
  const sendHID = useCallback(
    (ev: InputEvent) => {
      if (!canControl || !activeSharerId || !activeRtcClient) return;
      activeRtcClient.sendPeerInput(activeSharerId, ev);
    },
    [canControl, activeSharerId, activeRtcClient],
  );

  // Subscribe to Settings -> Remote Control Preferences (show host main cursor &
  // cross-OS Ctrl <-> Cmd shortcut mapping) so changes apply immediately live.
  useEffect(() => subscribeRemoteControlPrefs(setRemotePrefs), []);

  // Detect the remote host's OS when joining via a direct browser invite link
  // (where remoteHostOS wasn't supplied by the desktop peer probe).
  useEffect(() => {
    if (isHost || viewerSession?.remoteHostOS) return;
    let cancelled = false;
    void api
      .getHealth()
      .then((h) => {
        if (!cancelled && h?.host_os) setDetectedRemoteOS(h.host_os);
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [isHost, viewerSession?.remoteHostOS]);

  // Apply the Settings "Show main machine cursor while controlling" preference
  // immediately whenever remote control connects or the preference is toggled.
  useEffect(() => {
    if (!canControl || !activeRtcClient || !activeRtcConnected) return;
    activeRtcClient.setRemoteCursorVisible(remotePrefs.showHostCursor);
  }, [canControl, activeRtcClient, activeRtcConnected, remotePrefs.showHostCursor]);

  // Sync Stream Quality & HDR preferences (Native 4K, HEVC/H.264 High, 10-bit HDR)
  // to the remote host immediately on connect and whenever toggled in Settings.
  useEffect(() => {
    if (isHost || !activeRtcClient || !activeRtcConnected) return;
    activeRtcClient.sendStreamPreferences(remotePrefs);
  }, [
    isHost,
    activeRtcClient,
    activeRtcConnected,
    remotePrefs.nativeResolution,
    remotePrefs.preferredCodec,
    remotePrefs.hdrEnabled,
    remotePrefs,
  ]);

  const localIsMac = useMemo(() => isLocalMacOS(), []);
  const effectiveRemoteOS = viewerSession?.remoteHostOS || detectedRemoteOS;
  const shouldSwapCtrlCmd =
    remotePrefs.mapCrossOSModifiers &&
    Boolean(effectiveRemoteOS) &&
    localIsMac !== isMacOSName(effectiveRemoteOS);

  // TeamViewer / AnyDesk-style FULL keyboard capture whenever remote control is
  // active on the screen stage (unless typing inside Chat or a dialog/input).
  // Captures Tab, Esc, Cmd/Super, Alt, Ctrl+C/V, F1-F12, arrows, and all keys
  // directly at the window capture phase (plus native macOS WKWebView bridge so
  // AppKit menus never hijack Cmd+C/V/X/A/Z/R/W/H/M).
  const fullKeyboardActive =
    canControl &&
    stageView === 'screen' &&
    annotationTool === 'off' &&
    !shortcutsOpen &&
    !qrOpen &&
    !roomClosedState;

  const pressedRemoteKeysRef = useRef<Set<number>>(new Set());

  const dispatchRemoteKey = useCallback(
    (rawHid: number, pressed: boolean, rawMods: string[]) => {
      if (!rawHid) return;
      const { hid, modifiers } = remapCrossOSKey(rawHid, rawMods, shouldSwapCtrlCmd);
      if (pressed) {
        pressedRemoteKeysRef.current.add(hid);
        sendHID({ kind: 'key_down', hid_code: hid, modifiers });
      } else {
        pressedRemoteKeysRef.current.delete(hid);
        sendHID({ kind: 'key_up', hid_code: hid, modifiers });
        // macOS browsers omit keyup for regular keys pressed while Command (Meta)
        // was held; release any lingering non-modifier keys when Meta lifts.
        if (rawHid === 227 || rawHid === 231) {
          for (const stuck of Array.from(pressedRemoteKeysRef.current)) {
            if (!isModifierHID(stuck)) {
              pressedRemoteKeysRef.current.delete(stuck);
              sendHID({ kind: 'key_up', hid_code: stuck, modifiers: [] });
            }
          }
        }
      }
    },
    [sendHID, shouldSwapCtrlCmd],
  );

  const releaseAllRemoteKeys = useCallback(() => {
    if (pressedRemoteKeysRef.current.size > 0) {
      for (const hid of Array.from(pressedRemoteKeysRef.current)) {
        sendHID({ kind: 'key_up', hid_code: hid, modifiers: [] });
      }
      pressedRemoteKeysRef.current.clear();
    }
    sendHID({ kind: 'release_all' });
  }, [sendHID]);

  useEffect(() => {
    const win = window as Window & {
      webkit?: {
        messageHandlers?: {
          remoteKeyboard?: { postMessage: (msg: { active: boolean }) => void };
        };
      };
      __tailassistNativeKey?: (hid: number, pressed: boolean, mods: string[]) => void;
      __tailassistNativeBlur?: () => void;
    };

    const postNativeKeyboardActive = (active: boolean) => {
      try {
        win.webkit?.messageHandlers?.remoteKeyboard?.postMessage({ active });
      } catch {
        // Not running inside macOS WKWebView.
      }
    };

    if (!fullKeyboardActive) {
      postNativeKeyboardActive(false);
      return;
    }

    const syncNativeActive = () => {
      const editable = isEditableKeyboardTarget(document.activeElement);
      postNativeKeyboardActive(!editable);
    };
    syncNativeActive();

    win.__tailassistNativeKey = (hid: number, pressed: boolean, mods: string[]) => {
      if (isEditableKeyboardTarget(document.activeElement)) return;
      dispatchRemoteKey(hid, pressed, Array.isArray(mods) ? mods : []);
    };
    win.__tailassistNativeBlur = () => {
      releaseAllRemoteKeys();
    };

    const handleGlobalRemoteKey = (e: KeyboardEvent, pressed: boolean) => {
      if (isEditableKeyboardTarget(e.target) || isEditableKeyboardTarget(document.activeElement)) {
        return;
      }
      // Keep global panic revoke shortcut reserved locally.
      if (e.ctrlKey && e.altKey && e.shiftKey && e.key === 'Backspace') {
        return;
      }
      const hid = browserKeyToHID(e.code, e.key);
      if (!hid) return;
      e.preventDefault();
      e.stopPropagation();
      dispatchRemoteKey(hid, pressed, extractModifiers(e));
    };

    const onKeyDown = (e: KeyboardEvent) => handleGlobalRemoteKey(e, true);
    const onKeyUp = (e: KeyboardEvent) => handleGlobalRemoteKey(e, false);
    const onBlur = () => releaseAllRemoteKeys();
    const onVisibility = () => {
      if (document.hidden) releaseAllRemoteKeys();
    };
    const onFocusChange = () => {
      // Defer 1 tick so document.activeElement reflects the newly focused node.
      window.setTimeout(syncNativeActive, 0);
    };

    window.addEventListener('keydown', onKeyDown, true);
    window.addEventListener('keyup', onKeyUp, true);
    window.addEventListener('blur', onBlur);
    document.addEventListener('visibilitychange', onVisibility);
    document.addEventListener('focusin', onFocusChange, true);
    document.addEventListener('focusout', onFocusChange, true);

    // Engage Chromium Keyboard Lock API when fullscreen so even browser/OS combos
    // (Ctrl+W, Ctrl+T, Alt+Tab, Escape) forward cleanly to the remote computer.
    const kb = (
      navigator as Navigator & {
        keyboard?: { lock?: (codes?: string[]) => Promise<void>; unlock?: () => void };
      }
    ).keyboard;
    const syncKeyboardLock = () => {
      if (!kb) return;
      if (document.fullscreenElement) {
        void kb.lock?.().catch(() => {});
      } else {
        kb.unlock?.();
      }
    };
    syncKeyboardLock();
    document.addEventListener('fullscreenchange', syncKeyboardLock);

    return () => {
      postNativeKeyboardActive(false);
      delete win.__tailassistNativeKey;
      delete win.__tailassistNativeBlur;
      releaseAllRemoteKeys();
      window.removeEventListener('keydown', onKeyDown, true);
      window.removeEventListener('keyup', onKeyUp, true);
      window.removeEventListener('blur', onBlur);
      document.removeEventListener('visibilitychange', onVisibility);
      document.removeEventListener('focusin', onFocusChange, true);
      document.removeEventListener('focusout', onFocusChange, true);
      document.removeEventListener('fullscreenchange', syncKeyboardLock);
      kb?.unlock?.();
    };
  }, [fullKeyboardActive, dispatchRemoteKey, releaseAllRemoteKeys]);

  // Cache the remote <video> bounding rect via ResizeObserver/scroll/resize so
  // 60Hz mouse_move pointer events avoid forcing synchronous browser layout reflow.
  const remoteRectRef = useRef<DOMRect | null>(null);
  const refreshRemoteRect = useCallback(() => {
    const el = remoteVideoRef.current ?? stageRef.current;
    remoteRectRef.current = el ? el.getBoundingClientRect() : null;
  }, []);

  useEffect(() => {
    if (!isSomeoneElseSharing) return;
    refreshRemoteRect();
    const vid = remoteVideoRef.current;
    const stage = stageRef.current;
    let ro: ResizeObserver | null = null;
    if (typeof ResizeObserver !== 'undefined') {
      ro = new ResizeObserver(refreshRemoteRect);
      if (vid) ro.observe(vid);
      if (stage) ro.observe(stage);
    }
    window.addEventListener('resize', refreshRemoteRect, { passive: true });
    window.addEventListener('scroll', refreshRemoteRect, { passive: true });
    return () => {
      ro?.disconnect();
      window.removeEventListener('resize', refreshRemoteRect);
      window.removeEventListener('scroll', refreshRemoteRect);
    };
  }, [isSomeoneElseSharing, refreshRemoteRect]);

  const pointerCoordsFromEvent = (e: React.PointerEvent<HTMLDivElement>, forceMeasure = false) => {
    const vid = remoteVideoRef.current;
    if (forceMeasure || !remoteRectRef.current) {
      remoteRectRef.current = (vid ?? e.currentTarget).getBoundingClientRect();
    }
    const rect = remoteRectRef.current;
    return normalizePointerInViewport(
      e.clientX,
      e.clientY,
      rect,
      fitMode === 'fit' ? (vid?.videoWidth ?? 0) : 0,
      fitMode === 'fit' ? (vid?.videoHeight ?? 0) : 0,
    );
  };

  const handlePointerMove = (e: React.PointerEvent<HTMLDivElement>) => {
    if (!canControl || annotationTool !== 'off' || stageView !== 'screen') return;
    const now = performance.now();
    if (now - lastMoveRef.current < 16) return;
    lastMoveRef.current = now;
    const c = pointerCoordsFromEvent(e, false);
    sendHID({ kind: 'mouse_move', display_id: 'display-0', x: c.x, y: c.y });
  };

  const handlePointerButton = (e: React.PointerEvent<HTMLDivElement>, pressed: boolean) => {
    if (!canControl || annotationTool !== 'off' || stageView !== 'screen') return;
    if (pressed) {
      refreshRemoteRect();
      // Return full keyboard capture to the remote computer when clicking the stage.
      if (
        document.activeElement instanceof HTMLElement &&
        document.activeElement !== document.body
      ) {
        document.activeElement.blur();
      }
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
      modifiers: extractModifiers(e),
    });
  };

  const handleWheel = (e: React.WheelEvent<HTMLDivElement>) => {
    if (!canControl || annotationTool !== 'off' || stageView !== 'screen') return;
    const dx = normalizeWheelDelta(e.deltaX, e.deltaMode);
    const dy = normalizeWheelDelta(e.deltaY, e.deltaMode);
    if (dx === 0 && dy === 0) return;
    sendHID({
      kind: 'mouse_wheel',
      display_id: 'display-0',
      delta_x: dx,
      delta_y: dy,
    });
  };

  // Release any held remote mouse/keyboard state immediately when entering Laser
  // or Draw mode so annotation never triggers or drags remote OS cursor input.
  useEffect(() => {
    if (annotationTool !== 'off' && canControl) {
      sendHID({ kind: 'release_all' });
    }
  }, [annotationTool, canControl, sendHID]);

  // Reset dynamic cursor shape when control is inactive.
  useEffect(() => {
    if (!canControl || !isSomeoneElseSharing) {
      setRemoteCursorShape(null);
    }
  }, [canControl, isSomeoneElseSharing]);

  const activeRemoteCursorCSS =
    canControl && stageView === 'screen' && isSomeoneElseSharing && annotationTool === 'off'
      ? resolveDynamicCursorCSS(remoteCursorShape)
      : undefined;

  const handleFullscreen = async () => {
    if (!stageRef.current) return;
    if (document.fullscreenElement) {
      await document.exitFullscreen();
    } else {
      await stageRef.current.requestFullscreen();
    }
  };

  const incomingFileOffers = transfers.filter(
    (t) => t.status === 'offered' && t.sender_peer_id !== 'p_host',
  );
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

  const activeSnap = isHost ? hostMeetSnap : rtcSnap;
  const rttMs =
    activeSnap.hostStats?.rtt_ms && activeSnap.hostStats.rtt_ms > 0
      ? Math.round(activeSnap.hostStats.rtt_ms)
      : activeSnap.localRttMs !== null
        ? Math.round(activeSnap.localRttMs)
        : null;

  const activeCodecLabel = useMemo(() => {
    const c = (activeSnap.activeCodec || activeSnap.hostStats?.active_codec || '').toLowerCase();
    if (c === 'h265_hdr' || activeSnap.activeHDR || activeSnap.hostStats?.active_hdr) {
      return 'HEVC HDR';
    }
    if (c === 'h265' || c === 'hevc') return 'HEVC';
    if (c === 'h264') return 'H.264';
    if (c === 'vp8') return 'VP8';
    return '';
  }, [
    activeSnap.activeCodec,
    activeSnap.activeHDR,
    activeSnap.hostStats?.active_codec,
    activeSnap.hostStats?.active_hdr,
  ]);
  const activeStreamResLabel =
    activeSnap.videoWidth && activeSnap.videoHeight
      ? `${activeSnap.videoWidth}×${activeSnap.videoHeight}${activeSnap.videoFps ? ` ${activeSnap.videoFps}fps` : ''}`
      : '';

  const localInputReady = isHost ? inputReady : Boolean(localDaemonStatus?.input_ready);
  const inputBackend = isHost
    ? (roomStats?.input_backend ?? hostHealth?.input_backend ?? '')
    : (localDaemonStatus?.input_backend ?? '');
  const inputHint = isHost
    ? (roomStats?.input_hint ?? hostHealth?.input_hint ?? '')
    : (localDaemonStatus?.input_hint ?? '');
  const shareStarting = isHost ? nativeStarting : peerShareStarting;

  const formattedPin =
    hostRoom?.pin && hostRoom.pin.length === 6
      ? `${hostRoom.pin.slice(0, 3)}-${hostRoom.pin.slice(3)}`
      : (hostRoom?.pin ?? '');

  const inspectorTabs: Array<{
    id: Exclude<DrawerTab, null>;
    label: string;
    badge?: number | boolean;
    icon: typeof Monitor;
  }> = [
    {
      id: 'activity',
      label: 'Chat & Files',
      badge:
        isHost && incomingFileOffers.length > 0
          ? incomingFileOffers.length
          : unreadActivity > 0
            ? unreadActivity
            : undefined,
      icon: MessageSquare,
    },
    {
      id: 'people',
      label: 'People & Control',
      badge:
        (isHost ? pendingGuests.length : 0) + controlRequests.length > 0
          ? (isHost ? pendingGuests.length : 0) + controlRequests.length
          : roomMembers.length > 1
            ? roomMembers.length
            : undefined,
      icon: Users,
    },
    ...(isHost ? [{ id: 'capture' as const, label: 'Display', icon: Monitor }] : []),
    {
      id: 'meet',
      label: 'Meet Audio & Video',
      badge: meetPeers.length > 0 ? meetPeers.length : undefined,
      icon: Video,
    },
  ];

  const defaultDrawerTab: Exclude<DrawerTab, null> = 'activity';

  return (
    <div className="flex h-full min-h-0 flex-1 flex-col overflow-hidden bg-canvas text-ink">
      {/* Slim 44px Studio Title Bar */}
      <header className="flex min-h-11 shrink-0 flex-wrap items-center justify-between gap-2 border-b border-line bg-rail px-3 py-1.5">
        <div className="flex min-w-0 items-center gap-2.5">
          {isHost && onBackHome && (
            <button
              type="button"
              onClick={onBackHome}
              aria-label="Back to Devices"
              title="Back to Devices"
              className="inline-flex h-7 w-7 items-center justify-center rounded-md text-ink-2 transition hover:bg-surface hover:text-ink"
            >
              <ArrowLeft className="h-4 w-4" />
            </button>
          )}
          <span className="truncate text-[13px] font-semibold tracking-tight text-ink">
            {isDirectRemote
              ? `Remote Access · ${viewerSession?.remoteHostLabel || activeSharerName || hostRoom?.title || 'Device'}`
              : (hostRoom?.title ?? 'TailAssist Meeting')}
          </span>
          <span className="hidden h-3.5 w-px bg-line-strong sm:inline-block" aria-hidden="true" />
          <span className="hidden items-center gap-1.5 font-mono text-[11px] text-ink-2 sm:inline-flex">
            <span
              className={`h-1.5 w-1.5 rounded-full ${
                activeSharerId || activeRtcConnected || isHost ? 'bg-live' : 'bg-warn'
              }`}
            />
            {isMeSharing
              ? `Sharing your screen · ${roomMembers.length} in meeting`
              : isSomeoneElseSharing
                ? `${isDirectRemote ? 'Controlling' : 'Viewing'} ${activeSharerName}’s screen${activeCodecLabel ? ` · ${activeCodecLabel}` : ''}${activeStreamResLabel ? ` · ${activeStreamResLabel}` : ''}${rttMs !== null ? ` · ${rttMs}ms` : ''}${activeSnap.relayed ? ` · ${t('session.relay')}` : ''}`
                : isHost || activeRtcConnected
                  ? `Meet Call · ${roomMembers.length} ${roomMembers.length === 1 ? 'member' : 'members'}`
                  : `${t('session.connecting')} (${activeSnap.connectionState})`}
          </span>
        </div>

        <div className="flex flex-wrap items-center gap-1.5">
          {isHost && hostRoom && !isDirectRemote && (
            <>
              {/* Separate unambiguous Code Copy + Require Code Toggle + Copy Link buttons */}
              {requirePin ? (
                <div className="inline-flex h-7 items-center overflow-hidden rounded-md border border-line-strong bg-canvas">
                  <button
                    type="button"
                    onClick={() => void handleCopy('pin', hostRoom.pin ?? '')}
                    title="Copy 6-digit meeting code"
                    className="inline-flex h-full items-center gap-1.5 whitespace-nowrap px-2.5 font-mono text-[11px] font-semibold tracking-wide text-ink transition hover:bg-surface"
                  >
                    <span className="text-[10px] font-medium uppercase text-ink-3">Code</span>
                    <span>{copiedKey === 'pin' ? 'Copied' : formattedPin}</span>
                    {copiedKey === 'pin' ? (
                      <Check className="h-3 w-3 text-live-text" />
                    ) : (
                      <Copy className="h-3 w-3 text-ink-3" />
                    )}
                  </button>
                  <button
                    type="button"
                    disabled={togglingPin}
                    onClick={() => void handleToggleRequirePin()}
                    aria-label="Join code required — click to disable code requirement"
                    title="Join code required — click to allow joining via link without code"
                    className="inline-flex h-full items-center border-l border-line px-1.5 text-ink-2 transition hover:bg-surface hover:text-ink disabled:opacity-50"
                  >
                    <Lock className="h-3 w-3 text-live-text" />
                  </button>
                </div>
              ) : (
                <button
                  type="button"
                  disabled={togglingPin}
                  onClick={() => void handleToggleRequirePin()}
                  title="Join code disabled — click to require a 6-digit code"
                  className="inline-flex h-7 items-center gap-1.5 whitespace-nowrap rounded-md border border-line-strong bg-surface px-2.5 text-[11px] font-medium text-ink-2 transition hover:border-accent hover:text-ink disabled:opacity-50"
                >
                  <LockOpen className="h-3 w-3 text-warn-text" />
                  <span>No Code</span>
                </button>
              )}

              <button
                type="button"
                onClick={() => void handleCopy('link', shareUrl)}
                title="Copy meeting invite link"
                className="ta-control-shadow inline-flex h-7 items-center gap-1.5 whitespace-nowrap rounded-md border border-line-strong bg-surface px-2.5 text-[11.5px] font-medium text-ink transition hover:border-accent hover:bg-surface-hover"
              >
                {copiedKey === 'link' ? (
                  <Check className="h-3 w-3 text-live-text" />
                ) : (
                  <Link2 className="h-3.5 w-3.5 text-accent-text" />
                )}
                <span>{copiedKey === 'link' ? 'Copied Link' : 'Copy Link'}</span>
              </button>

              {shareIpUrl && (
                <button
                  type="button"
                  title="Copy direct Tailscale IP link (DNS bypass)"
                  onClick={() => void handleCopy('ip-link', shareIpUrl)}
                  className="ta-control-shadow inline-flex h-7 items-center gap-1 rounded-md border border-line-strong bg-surface px-2 text-[11.5px] font-medium text-ink-2 transition hover:bg-surface-hover hover:text-ink"
                >
                  {copiedKey === 'ip-link' ? (
                    <Check className="h-3 w-3 text-live-text" />
                  ) : (
                    <Copy className="h-3 w-3 text-ink-3" />
                  )}
                  {copiedKey === 'ip-link' ? 'Copied IP' : 'IP'}
                </button>
              )}

              <button
                type="button"
                aria-label="Show QR code"
                title="Scan QR code to join from phone, iPad, or Mac"
                onClick={() => setQrOpen(true)}
                className="ta-control-shadow inline-flex h-7 items-center gap-1 rounded-md border border-line-strong bg-surface px-2 text-[11.5px] font-medium text-ink-2 transition hover:bg-surface-hover hover:text-ink"
              >
                <QrCode className="h-3.5 w-3.5 text-ink-3" />
                QR
              </button>
            </>
          )}

          {/* Sharer's quick Allow/Stop Remote Control action (works for Host A AND Member B!) */}
          {isMeSharing && otherMembers.length > 0 && myCanBeControlled && !anyControlGranted && (
            <button
              type="button"
              title="Allow a room member to control your mouse & keyboard"
              onClick={() => {
                if (otherMembers.length === 1) {
                  void handleToggleControl(otherMembers[0].id, true);
                } else {
                  setDrawer('people');
                }
              }}
              className="ta-primary-shadow inline-flex h-7 items-center gap-1.5 rounded-md bg-accent px-2.5 text-[11.5px] font-semibold text-accent-ink transition hover:bg-accent-hover"
            >
              <MousePointer2 className="h-3.5 w-3.5" />
              Allow Control
            </button>
          )}

          {isMeSharing && anyControlGranted && (
            <button
              type="button"
              title="Revoke all remote control on your computer immediately (Ctrl+Alt+Shift+Backspace)"
              onClick={() => void handlePanicCut()}
              className="inline-flex h-7 items-center gap-1.5 rounded-md bg-danger px-2.5 text-[11.5px] font-semibold text-white transition hover:brightness-110"
            >
              <OctagonAlert className="h-3.5 w-3.5" />
              Stop Control
            </button>
          )}

          {/* Viewer's Control status + Request Control action (works for Host A viewing B AND Member B viewing A!) */}
          {isSomeoneElseSharing && (
            <>
              <span
                className={`inline-flex h-7 items-center gap-1.5 rounded-md border px-2.5 text-[11.5px] font-medium ${
                  canControl
                    ? 'border-warn/40 bg-warn-soft text-warn-text'
                    : 'border-line-strong bg-surface text-ink-2'
                }`}
              >
                {canControl ? (
                  <>
                    <MousePointer2 className="h-3 w-3" />
                    Controlling {activeSharerName}
                  </>
                ) : (
                  <>
                    <ShieldCheck className="h-3 w-3 text-live-text" />
                    {t('session.viewOnly')}
                  </>
                )}
              </span>

              {activeRtcConnected && !canControl && activeSharerCanControl && (
                <button
                  type="button"
                  disabled={controlReqSent}
                  onClick={() => {
                    if (activeRtcClient?.requestControl(activeSharerId)) {
                      setControlReqSent(true);
                      setNotice(`Asked ${activeSharerName} for remote mouse & keyboard control.`);
                    }
                  }}
                  className="ta-primary-shadow inline-flex h-7 items-center gap-1.5 rounded-md bg-accent px-2.5 text-[11.5px] font-medium text-accent-ink transition hover:bg-accent-hover disabled:opacity-60"
                >
                  <MousePointer2 className="h-3 w-3" />
                  {controlReqSent ? 'Control Requested…' : 'Request Control'}
                </button>
              )}

              <button
                type="button"
                aria-pressed={hudVisible}
                aria-label={hudVisible ? t('hud.hide') : t('hud.show')}
                title={hudVisible ? t('hud.hide') : t('hud.show')}
                onClick={() => setHudVisible((v) => !v)}
                className={`inline-flex h-7 w-7 items-center justify-center rounded-md border transition ${
                  hudVisible
                    ? 'border-accent-border bg-accent-soft text-accent-text'
                    : 'border-line-strong bg-surface text-ink-2 hover:bg-surface-hover hover:text-ink'
                }`}
              >
                <Activity className="h-3.5 w-3.5" />
              </button>
            </>
          )}

          <LanguageSwitcher />
          <ThemeSwitcher compact />

          {/* Quick Inspector Toggle & Compact Unread Indicators */}
          <div className="flex items-center gap-0.5 border-l border-line pl-1.5">
            {!drawer &&
              inspectorTabs.map((tab) => {
                const Icon = tab.icon;
                return (
                  <button
                    key={tab.id}
                    type="button"
                    aria-label={tab.label}
                    title={tab.label}
                    onClick={() => openDrawer(tab.id)}
                    className="relative inline-flex h-7 w-7 items-center justify-center rounded-md text-ink-2 transition hover:bg-surface hover:text-ink"
                  >
                    <Icon className="h-3.5 w-3.5" />
                    {tab.badge && (
                      <span className="absolute top-1 right-1 h-1.5 w-1.5 rounded-full bg-warn" />
                    )}
                  </button>
                );
              })}

            <button
              type="button"
              aria-label={t('shortcuts.title')}
              title={`${t('shortcuts.title')} (?)`}
              onClick={() => setShortcutsOpen((v) => !v)}
              className={`inline-flex h-7 w-7 items-center justify-center rounded-md transition ${
                shortcutsOpen
                  ? 'bg-surface-active text-ink'
                  : 'text-ink-2 hover:bg-surface hover:text-ink'
              }`}
            >
              <Keyboard className="h-3.5 w-3.5" />
            </button>

            <button
              type="button"
              aria-label={drawer ? 'Hide inspector' : 'Show inspector'}
              title={drawer ? 'Hide inspector' : 'Show inspector'}
              onClick={() => setDrawer((curr) => (curr ? null : defaultDrawerTab))}
              className={`inline-flex h-7 w-7 items-center justify-center rounded-md transition ${
                drawer ? 'bg-surface-active text-ink' : 'text-ink-2 hover:bg-surface hover:text-ink'
              }`}
            >
              <PanelRight className="h-3.5 w-3.5" />
            </button>
          </div>
        </div>
      </header>

      {/* Inline Knock / Approval Hairline Strips (Host only) */}
      {isHost && pendingGuests.length > 0 && (
        <div className="shrink-0 divide-y divide-line border-b border-line">
          {pendingGuests.map((guest) => (
            <div
              key={guest.id}
              className="flex flex-wrap items-center justify-between gap-3 bg-warn-soft/60 px-4 py-2 text-xs"
            >
              <div className="flex items-center gap-2">
                <span className="h-2 w-2 animate-pulse rounded-full bg-warn" />
                <span className="font-semibold text-ink">{guest.display_name}</span>
                <span className="text-ink-2">wants to join this meeting</span>
              </div>
              <div className="flex items-center gap-1.5">
                <button
                  type="button"
                  disabled={busyId === guest.id}
                  onClick={() => void handleApprove(guest.id, false)}
                  className="ta-primary-shadow inline-flex h-7 items-center gap-1 rounded-md bg-accent px-2.5 font-medium text-accent-ink transition hover:bg-accent-hover"
                >
                  <UserCheck className="h-3.5 w-3.5" />
                  Admit to Meeting
                </button>
                <button
                  type="button"
                  disabled={busyId === guest.id}
                  onClick={() => void handleRevoke(guest.id)}
                  className="inline-flex h-7 items-center gap-1 rounded-md px-2 text-danger-text transition hover:bg-danger-soft"
                >
                  <UserX className="h-3.5 w-3.5" />
                  Decline
                </button>
              </div>
            </div>
          ))}
        </div>
      )}

      {/* Inline Remote Control Request Strip (shown to whoever is currently sharing: Host A OR Member B!) */}
      {isMeSharing && controlRequests.length > 0 && (
        <div className="shrink-0 divide-y divide-line border-b border-line">
          {controlRequests.map((req) => (
            <div
              key={req.participantId}
              className="flex flex-wrap items-center justify-between gap-3 bg-warn-soft/75 px-4 py-2 text-xs"
            >
              <div className="flex items-center gap-2">
                <MousePointer2 className="h-3.5 w-3.5 text-warn-text" />
                <span className="font-semibold text-ink">{req.displayName}</span>
                <span className="text-ink-2">
                  is requesting remote mouse &amp; keyboard control of your screen
                </span>
              </div>
              <div className="flex items-center gap-1.5">
                <button
                  type="button"
                  disabled={busyId === req.participantId}
                  onClick={() => void handleToggleControl(req.participantId, true)}
                  className="ta-primary-shadow inline-flex h-7 items-center gap-1 rounded-md bg-accent px-2.5 font-medium text-accent-ink transition hover:bg-accent-hover"
                >
                  <MousePointer2 className="h-3.5 w-3.5" />
                  Allow Remote Control
                </button>
                <button
                  type="button"
                  onClick={() =>
                    setControlRequests((prev) =>
                      prev.filter((r) => r.participantId !== req.participantId),
                    )
                  }
                  className="inline-flex h-7 items-center rounded-md px-2 text-ink-2 transition hover:bg-surface hover:text-ink"
                >
                  Dismiss
                </button>
              </div>
            </div>
          ))}
        </div>
      )}

      {/* Inline Incoming File Offer Strip (Host only) */}
      {isHost && incomingFileOffers.length > 0 && (
        <div className="shrink-0 divide-y divide-line border-b border-line">
          {incomingFileOffers.map((tr) => (
            <div
              key={tr.id}
              className="flex flex-wrap items-center justify-between gap-3 bg-live-soft/50 px-4 py-2 text-xs"
            >
              <div className="flex items-center gap-2">
                <FileUp className="h-3.5 w-3.5 text-live-text" />
                <span className="font-semibold text-ink">{tr.sender_name || 'Viewer'}</span>
                <span className="text-ink-2">wants to send</span>
                <span className="font-mono text-ink">{tr.safe_file_name}</span>
                <span className="text-ink-3">({formatSize(tr.size_bytes)})</span>
              </div>
              <div className="flex items-center gap-1.5">
                <button
                  type="button"
                  onClick={() => void handleHostTransferDecision(tr.id, true)}
                  className="ta-primary-shadow h-7 rounded-md bg-accent px-2.5 font-medium text-accent-ink hover:bg-accent-hover"
                >
                  Accept File
                </button>
                <button
                  type="button"
                  onClick={() => void handleHostTransferDecision(tr.id, false)}
                  className="h-7 rounded-md px-2 text-danger-text hover:bg-danger-soft"
                >
                  Decline
                </button>
              </div>
            </div>
          ))}
        </div>
      )}

      {(notice ||
        shareState.error ||
        peerBrowserShareState.error ||
        localDaemonStatus?.error ||
        activeSnap.error ||
        activeSnap.lastControlNotice) && (
        <div className="flex shrink-0 items-center justify-between gap-2 border-b border-line bg-surface px-4 py-1.5 text-xs text-ink-2">
          <span>
            {shareState.error ??
              peerBrowserShareState.error ??
              localDaemonStatus?.error ??
              activeSnap.error ??
              notice ??
              activeSnap.lastControlNotice}
          </span>
          <button
            type="button"
            onClick={() => setNotice(null)}
            className="text-ink-3 hover:text-ink"
          >
            <X className="h-3.5 w-3.5" />
          </button>
        </div>
      )}

      {/* Unified Meet-First + Bidirectional Screen Share Stage + Collapsible Right Inspector Rail */}
      <div className="flex min-h-0 flex-1 flex-col overflow-hidden lg:flex-row">
        <div
          ref={stageRef}
          role="application"
          aria-label="Meeting and remote screen stage"
          onDragOver={handleStageDragOver}
          onDragLeave={handleStageDragLeave}
          onDrop={handleStageDrop}
          onPointerMove={handlePointerMove}
          onPointerDown={(e) => handlePointerButton(e, true)}
          onPointerUp={(e) => handlePointerButton(e, false)}
          onPointerCancel={() => {
            if (canControl && annotationTool === 'off') sendHID({ kind: 'release_all' });
          }}
          onContextMenu={(e) => {
            if (
              stageView === 'screen' &&
              isSomeoneElseSharing &&
              (canControl || annotationTool !== 'off')
            ) {
              e.preventDefault();
            }
          }}
          onWheel={handleWheel}
          style={activeRemoteCursorCSS ? { cursor: activeRemoteCursorCSS } : undefined}
          className={`relative flex min-h-0 flex-1 select-none items-center justify-center overflow-hidden bg-stage pb-16 transition ${
            dragOver
              ? 'ring-2 ring-inset ring-accent'
              : canControl &&
                  stageView === 'screen' &&
                  isSomeoneElseSharing &&
                  annotationTool === 'off'
                ? 'ring-1 ring-inset ring-warn/60'
                : ''
          }`}
        >
          {/* Incoming remote screen video (used whenever ANOTHER member A or B is sharing) */}
          <video
            ref={remoteVideoRef}
            autoPlay
            playsInline
            muted={audioMuted}
            style={activeRemoteCursorCSS ? { cursor: activeRemoteCursorCSS } : undefined}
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
            onPlaying={(e) => {
              if (e.currentTarget.videoWidth > 0) setRemoteVideoReady(true);
            }}
            onResize={(e) => {
              if (e.currentTarget.videoWidth > 0) setRemoteVideoReady(true);
            }}
            className={`h-full w-full transition-opacity ${
              fitMode === 'fit' ? 'object-contain' : 'object-none'
            } ${
              stageView !== 'screen' || !isSomeoneElseSharing
                ? 'hidden'
                : remoteVideoReady
                  ? 'opacity-100'
                  : 'opacity-0'
            }`}
          />

          {/* Local browser screen-share preview (only when using browser getDisplayMedia) */}
          <video
            ref={hostVideoRef}
            autoPlay
            muted
            playsInline
            className={`h-full w-full object-contain transition-opacity ${
              stageView !== 'screen' || !isMeSharing || !localSharePreviewStream
                ? 'hidden'
                : 'opacity-100'
            }`}
          />

          {stageView === 'screen' ? (
            isSomeoneElseSharing ? (
              <>
                <RemoteTouchLayer
                  stageRef={stageRef}
                  videoRef={remoteVideoRef}
                  enabled={canControl && annotationTool === 'off'}
                  send={sendHID}
                  fitMode={fitMode}
                />
                <AnnotationCanvas
                  stageRef={stageRef}
                  videoRef={remoteVideoRef}
                  fitMode={fitMode}
                  store={annotationStoreRef.current}
                  revision={annotationRevision}
                  tool={annotationTool}
                  color={annotationColor}
                  selfActorId={myActorId || 'member'}
                  selfActorName={
                    isHost
                      ? (hostRoom?.host_name ?? 'Host')
                      : viewerSession?.displayName || 'Member'
                  }
                  remoteCursors={remoteCursorsRef.current}
                  redrawRef={canvasRedrawRef}
                  onEmit={handleEmitAnnotation}
                />

                {/* Top-left sharer indicator pill (+ full keyboard, host cursor toggle & dual-cursor status) */}
                <div
                  data-touch-ui="true"
                  onPointerDown={(e) => e.stopPropagation()}
                  onPointerMove={(e) => e.stopPropagation()}
                  onPointerUp={(e) => e.stopPropagation()}
                  className="absolute top-3 left-3 z-20 flex flex-wrap items-center gap-2"
                >
                  <div className="flex items-center gap-2 rounded-full border border-line-strong bg-dock px-3 py-1 text-[11.5px] font-medium text-ink backdrop-blur-md">
                    <span className="h-1.5 w-1.5 rounded-full bg-live" />
                    <span>{activeSharerName}’s screen</span>
                  </div>
                  {canControl && annotationTool === 'off' && (
                    <div
                      title="Full keyboard and mouse control active — type directly as if seated at the remote computer (click Fullscreen to capture OS shortcuts too)"
                      className="hidden items-center gap-1.5 rounded-full border border-live/35 bg-dock px-2.5 py-1 text-[11px] font-medium text-live-text backdrop-blur-md sm:flex"
                    >
                      <Keyboard className="h-3 w-3" />
                      <span>Full Keyboard</span>
                    </div>
                  )}
                  {canControl && annotationTool !== 'off' && (
                    <button
                      type="button"
                      onClick={() => setAnnotationTool('off')}
                      title="Remote cursor and keyboard control are paused while annotating — click or press Esc to resume control"
                      className="flex items-center gap-1.5 rounded-full border border-warn/50 bg-dock px-2.5 py-1 text-[11px] font-medium text-warn-text backdrop-blur-md transition hover:bg-surface"
                    >
                      <PenTool className="h-3 w-3" />
                      <span>
                        {annotationTool === 'laser' ? 'Laser' : 'Draw'} Mode · Cursor Locked
                      </span>
                      <span className="rounded bg-warn-soft px-1.5 py-0.5 text-[10px] font-semibold">
                        Resume (Esc)
                      </span>
                    </button>
                  )}
                  {dualCursorActive && canControl && (
                    <div
                      title="The main user is moving their mouse — your pointer is displayed as a named virtual cursor on both screens"
                      className="flex items-center gap-1.5 rounded-full border border-accent-border bg-accent-soft px-2.5 py-1 text-[11px] font-medium text-accent-text backdrop-blur-md"
                    >
                      <MousePointer2 className="h-3 w-3" />
                      <span>Dual pointer active</span>
                    </div>
                  )}
                </div>

                {!remoteVideoReady && (
                  <div className="pointer-events-none absolute inset-0 flex flex-col items-center justify-center p-6 text-center">
                    <div className="h-8 w-8 animate-spin rounded-full border-2 border-white/15 border-t-accent" />
                    <p className="mt-4 text-sm font-medium text-white">
                      Connecting to {activeSharerName}’s screen…
                    </p>
                    <p className="mt-1 text-xs text-[#8F98A8]">
                      {t('session.videoStartsAutomatically')}
                    </p>
                  </div>
                )}
              </>
            ) : isMeSharing ? (
              <>
                {localSharePreviewStream && (
                  <AnnotationCanvas
                    stageRef={stageRef}
                    videoRef={hostVideoRef}
                    fitMode="fit"
                    store={annotationStoreRef.current}
                    revision={annotationRevision}
                    tool={annotationTool}
                    color={annotationColor}
                    selfActorId={myActorId || 'member'}
                    selfActorName={
                      isHost
                        ? (hostRoom?.host_name ?? 'Host')
                        : viewerSession?.displayName || 'Member'
                    }
                    remoteCursors={remoteCursorsRef.current}
                    redrawRef={canvasRedrawRef}
                    onEmit={handleEmitAnnotation}
                  />
                )}
                {/* Floating Hideable Remote Control Active Indicator (in-app mirror of native OS HUD) */}
                {anyControlGranted && (
                  <div
                    data-touch-ui="true"
                    onPointerDown={(e) => e.stopPropagation()}
                    className="absolute top-3 left-1/2 z-30 -translate-x-1/2"
                  >
                    {inAppHudHidden ? (
                      <button
                        type="button"
                        onClick={() => setInAppHudHidden(false)}
                        title="Show Remote Control indicator"
                        className="ta-dock-shadow inline-flex items-center gap-2 rounded-full border border-warn/55 bg-dock px-3 py-1 text-[11px] font-medium text-warn-text backdrop-blur-md transition hover:bg-surface"
                      >
                        <span className="h-2 w-2 animate-pulse rounded-full bg-warn" />
                        <span className="font-mono text-[10.5px] text-ink-2">
                          {formatElapsedClock(inAppHudSec)}
                        </span>
                        <Eye className="h-3 w-3" />
                      </button>
                    ) : (
                      <div className="ta-dock-shadow flex items-center gap-2 rounded-full border border-warn/55 bg-dock py-1 pr-1.5 pl-3 text-[11.5px] font-medium text-ink backdrop-blur-md">
                        <span className="h-2 w-2 animate-pulse rounded-full bg-warn" />
                        <span className="rounded-full bg-warn-soft px-2 py-0.5 font-mono text-[9.5px] font-bold tracking-wide text-warn-text">
                          {isDirectRemote ? 'DIRECT' : 'REMOTE'}
                        </span>
                        <span className="max-w-[160px] truncate">
                          {myGrantedControllers
                            .map((id) => resolveParticipantLabel(id, roomMembers))
                            .join(', ')}
                        </span>
                        <span className="font-mono text-[10.5px] text-ink-3">
                          {formatElapsedClock(inAppHudSec)}
                        </span>
                        <span className="h-3.5 w-px bg-line-strong" aria-hidden="true" />
                        <button
                          type="button"
                          onClick={handleClearAnnotations}
                          title="Clear on-screen drawings"
                          className="inline-flex h-6 items-center rounded-full border border-line-strong bg-surface px-2 text-[10.5px] font-medium text-ink-2 transition hover:text-ink"
                        >
                          Clear
                        </button>
                        <button
                          type="button"
                          onClick={() => setInAppHudHidden(true)}
                          title="Collapse indicator"
                          className="inline-flex h-6 items-center gap-1 rounded-full border border-line-strong bg-surface px-2 text-[10.5px] font-medium text-ink-2 transition hover:text-ink"
                        >
                          <EyeOff className="h-3 w-3" />
                          Hide
                        </button>
                        <button
                          type="button"
                          onClick={() => void handlePanicCut()}
                          className="inline-flex h-6 items-center rounded-full bg-danger px-2.5 text-[10.5px] font-semibold text-white transition hover:brightness-110"
                        >
                          Stop
                        </button>
                      </div>
                    )}
                  </div>
                )}
                {!localSharePreviewStream && (
                  <div className="absolute inset-0 flex flex-col items-center justify-center p-6 text-center">
                    <div className="flex h-12 w-12 items-center justify-center rounded-xl border border-live/30 bg-live-soft text-live-text">
                      <MonitorUp className="h-5 w-5" />
                    </div>
                    <h2 className="mt-4 text-[15px] font-semibold tracking-tight text-white">
                      You are sharing your screen
                    </h2>
                    <p className="mt-1 max-w-md font-mono text-xs text-[#B4BCCB]">
                      {isHost
                        ? `${
                            nativeCapture?.displays.find(
                              (d) => d.id === nativeCapture.active_display_id,
                            )?.name ??
                            nativeCapture?.active_display_id ??
                            'Display'
                          } · ${nativeCapture?.active_codec === 'h265_hdr' || nativeCapture?.active_hdr ? 'HEVC HDR' : nativeCapture?.active_codec === 'h265' ? 'HEVC' : (nativeCapture?.active_codec ?? 'vp8').toUpperCase()} · ${(nativeCapture?.frames_sent ?? 0).toLocaleString()} frames sent`
                        : `${
                            localDaemonStatus?.displays?.find(
                              (d) => d.id === localDaemonStatus.display_id,
                            )?.name ??
                            localDaemonStatus?.display_id ??
                            'Display'
                          } · ${(localDaemonStatus?.codec ?? 'vp8').toUpperCase()} · ${(localDaemonStatus?.frames_sent ?? 0).toLocaleString()} frames sent`}
                    </p>
                    <p className="mt-1.5 max-w-sm text-xs leading-relaxed text-[#8F98A8]">
                      {otherMembers.length > 0
                        ? anyControlGranted
                          ? 'Remote mouse & keyboard control is active on your computer. Press Ctrl+Alt+Shift+Backspace anytime to stop.'
                          : myCanBeControlled
                            ? 'Members can view your screen. Click Allow Control whenever you want to hand over mouse & keyboard.'
                            : 'Members can view your screen. Enable local Accessibility input permissions to allow remote control.'
                        : 'Waiting for other members to join the meeting.'}
                    </p>
                    <div className="mt-5 flex flex-wrap items-center justify-center gap-2">
                      {otherMembers.length > 0 && myCanBeControlled && (
                        <button
                          type="button"
                          onClick={() => {
                            if (anyControlGranted) {
                              void handlePanicCut();
                            } else if (otherMembers.length === 1) {
                              void handleToggleControl(otherMembers[0].id, true);
                            } else {
                              setDrawer('people');
                            }
                          }}
                          className={`inline-flex h-8 items-center gap-1.5 rounded-md px-3.5 text-xs font-medium transition ${
                            anyControlGranted
                              ? 'bg-warn text-black hover:brightness-110'
                              : 'ta-primary-shadow bg-accent text-accent-ink hover:bg-accent-hover'
                          }`}
                        >
                          <MousePointer2 className="h-3.5 w-3.5" />
                          {anyControlGranted ? 'Stop Remote Control' : 'Allow Remote Control'}
                        </button>
                      )}
                      {isHost && (
                        <button
                          type="button"
                          onClick={() => setDrawer('capture')}
                          className="inline-flex h-8 items-center gap-1.5 rounded-md border border-white/15 bg-white/10 px-3.5 text-xs font-medium text-white transition hover:bg-white/15"
                        >
                          <Monitor className="h-3.5 w-3.5" />
                          Switch Display
                        </button>
                      )}
                      <button
                        type="button"
                        onClick={() => handleStopMyScreenShare(true)}
                        className="inline-flex h-8 items-center gap-1.5 rounded-md bg-danger/90 px-3.5 text-xs font-medium text-white transition hover:bg-danger"
                      >
                        <MonitorOff className="h-3.5 w-3.5" />
                        Stop Sharing
                      </button>
                    </div>
                  </div>
                )}
              </>
            ) : (
              <div className="absolute inset-0 flex flex-col items-center justify-center p-6 text-center">
                <div className="flex h-12 w-12 items-center justify-center rounded-xl border border-white/10 bg-white/5 text-[#B8C8FF]">
                  <MonitorUp className="h-5 w-5" />
                </div>
                <h2 className="mt-4 text-[15px] font-semibold tracking-tight text-white">
                  No one is sharing a screen
                </h2>
                <p className="mt-1 max-w-sm text-xs leading-relaxed text-[#9EA6B4]">
                  Any member in this meeting can share their screen and allow remote control
                  whenever needed.
                </p>
                <div className="mt-5 flex flex-wrap items-center justify-center gap-2">
                  <button
                    type="button"
                    disabled={shareStarting}
                    onClick={() => void handleStartMyScreenShare()}
                    className="ta-primary-shadow inline-flex h-9 items-center gap-2 rounded-md bg-accent px-4 text-xs font-medium text-accent-ink transition hover:bg-accent-hover disabled:opacity-50"
                  >
                    <MonitorUp className="h-4 w-4" />
                    {shareStarting ? 'Starting Share…' : 'Share Screen'}
                  </button>
                  <button
                    type="button"
                    onClick={() => setStageView('grid')}
                    className="inline-flex h-9 items-center gap-1.5 rounded-md border border-white/15 bg-white/5 px-3.5 text-xs font-medium text-[#D6DCE8] transition hover:bg-white/10"
                  >
                    <LayoutGrid className="h-3.5 w-3.5" />
                    Back to Meet Grid
                  </button>
                </div>
              </div>
            )
          ) : (
            <MeetStageGrid
              mode={stageView}
              participants={stageParticipants}
              pinnedId={pinnedMeetId}
              onTogglePin={handleTogglePin}
              onJoinMic={handleToggleMeetMic}
              onJoinCam={handleToggleMeetCam}
            />
          )}

          {hudVisible && isSomeoneElseSharing && (
            <div
              data-touch-ui="true"
              onPointerDown={(e) => e.stopPropagation()}
              onPointerMove={(e) => e.stopPropagation()}
              onPointerUp={(e) => e.stopPropagation()}
              onWheel={(e) => e.stopPropagation()}
              className="absolute top-12 left-3 z-30 max-w-[92%]"
            >
              <StatsHud
                getPc={() => activeRtcClient?.getPeerConnection() ?? null}
                hostStats={activeSnap.hostStats}
                visible={hudVisible}
              />
            </div>
          )}

          {dragOver && (
            <div className="pointer-events-none absolute inset-0 flex flex-col items-center justify-center gap-4 bg-black/75 backdrop-blur-xs">
              <div className="flex flex-col items-center gap-2 rounded-lg border border-dashed border-accent bg-accent-soft px-8 py-6 text-center">
                <FileUp className="h-7 w-7 text-[#B8C8FF]" />
                <p className="text-sm font-semibold text-white">Drop files or folders to share</p>
                <p className="font-mono text-[11px] text-[#B4BCCB]">
                  Resumable HTTPS · SHA-256 verified
                </p>
              </div>
              {transferDestinations.length > 0 && (
                <fieldset
                  aria-label="Drop destination"
                  className="pointer-events-auto flex items-center gap-2 rounded-full border border-line bg-surface/90 px-2 py-1.5"
                >
                  {transferDestinations.map((dest) => (
                    <button
                      key={dest}
                      type="button"
                      aria-pressed={dropDestination === dest}
                      onClick={() => setDropDestination(dest)}
                      className={`rounded-full px-3 py-1 text-xs font-medium transition ${
                        dropDestination === dest
                          ? 'bg-accent text-white'
                          : 'text-ink-2 hover:bg-surface-2'
                      }`}
                    >
                      {dest === 'downloads'
                        ? 'Downloads'
                        : dest === 'desktop'
                          ? 'Desktop'
                          : 'Clipboard'}
                    </button>
                  ))}
                </fieldset>
              )}
            </div>
          )}

          {/* Unified Floating Meet Actions Dock (Host A AND Joined Member B!) */}
          <div
            data-touch-ui="true"
            role="toolbar"
            aria-label="Meeting controls"
            onPointerDown={(e) => e.stopPropagation()}
            onPointerMove={(e) => e.stopPropagation()}
            onPointerUp={(e) => e.stopPropagation()}
            className="ta-dock-shadow absolute bottom-3.5 left-1/2 z-20 flex -translate-x-1/2 items-center gap-1 rounded-[10px] border border-line-strong bg-dock p-1 backdrop-blur-md"
          >
            <button
              type="button"
              aria-label={meetLocal.micOn ? 'Mute microphone' : 'Unmute microphone'}
              title={meetLocal.micOn ? 'Mute mic' : 'Unmute mic'}
              onClick={handleToggleMeetMic}
              className={`inline-flex h-8 w-8 items-center justify-center rounded-md transition ${
                meetLocal.micOn
                  ? 'bg-accent-soft text-accent-text'
                  : 'text-ink-2 hover:bg-surface-hover hover:text-ink'
              }`}
            >
              {meetLocal.micOn ? <Mic className="h-4 w-4" /> : <MicOff className="h-4 w-4" />}
            </button>

            <button
              type="button"
              aria-label={meetLocal.camOn ? 'Turn camera off' : 'Turn camera on'}
              title={meetLocal.camOn ? 'Turn camera off' : 'Turn camera on'}
              onClick={handleToggleMeetCam}
              className={`inline-flex h-8 w-8 items-center justify-center rounded-md transition ${
                meetLocal.camOn
                  ? 'bg-accent-soft text-accent-text'
                  : 'text-ink-2 hover:bg-surface-hover hover:text-ink'
              }`}
            >
              {meetLocal.camOn ? <Video className="h-4 w-4" /> : <VideoOff className="h-4 w-4" />}
            </button>

            <button
              type="button"
              disabled={shareStarting}
              onClick={() =>
                isMeSharing ? handleStopMyScreenShare(true) : void handleStartMyScreenShare()
              }
              className={`inline-flex h-8 items-center gap-1.5 rounded-md px-3 text-xs font-medium transition disabled:opacity-50 ${
                isMeSharing
                  ? 'bg-live-soft text-live-text hover:bg-surface-hover'
                  : 'ta-primary-shadow bg-accent text-accent-ink hover:bg-accent-hover'
              }`}
            >
              {isMeSharing ? (
                <>
                  <MonitorOff className="h-3.5 w-3.5" />
                  Stop Share
                </>
              ) : (
                <>
                  <MonitorUp className="h-3.5 w-3.5" />
                  {shareStarting ? 'Starting…' : 'Share Screen'}
                </>
              )}
            </button>

            {isMeSharing && otherMembers.length > 0 && myCanBeControlled && (
              <button
                type="button"
                onClick={() => {
                  if (anyControlGranted) {
                    void handlePanicCut();
                  } else if (otherMembers.length === 1) {
                    void handleToggleControl(otherMembers[0].id, true);
                  } else {
                    setDrawer('people');
                  }
                }}
                className={`inline-flex h-8 items-center gap-1.5 rounded-md px-2.5 text-xs font-medium transition ${
                  anyControlGranted
                    ? 'bg-warn text-black hover:brightness-110'
                    : 'border border-line-strong bg-surface text-ink hover:bg-surface-hover'
                }`}
              >
                <MousePointer2 className="h-3.5 w-3.5" />
                {anyControlGranted ? 'Stop Control' : 'Allow Control'}
              </button>
            )}

            <span className="mx-0.5 h-4 w-px bg-line-strong" aria-hidden="true" />

            {isSomeoneElseSharing && (
              <button
                type="button"
                aria-label={audioMuted ? 'Unmute shared audio' : 'Mute shared audio'}
                title={audioMuted ? 'Unmute shared audio' : 'Mute shared audio'}
                onClick={() => setAudioMuted((m) => !m)}
                className={`inline-flex h-8 w-8 items-center justify-center rounded-md transition ${
                  audioMuted
                    ? 'text-ink-2 hover:bg-surface-hover hover:text-ink'
                    : 'bg-accent-soft text-accent-text'
                }`}
              >
                {audioMuted ? <VolumeX className="h-4 w-4" /> : <Volume2 className="h-4 w-4" />}
              </button>
            )}

            {Boolean(activeSharerId) && (
              <>
                <button
                  type="button"
                  aria-label={t('annotate.laser')}
                  title={t('annotate.laser')}
                  onClick={() => {
                    setStageView('screen');
                    setAnnotationTool((cur) => (cur === 'laser' ? 'off' : 'laser'));
                  }}
                  className={`inline-flex h-8 w-8 items-center justify-center rounded-md transition ${
                    annotationTool === 'laser'
                      ? 'bg-accent-soft text-accent-text'
                      : 'text-ink-2 hover:bg-surface-hover hover:text-ink'
                  }`}
                >
                  <Crosshair className="h-3.5 w-3.5" />
                </button>

                <button
                  type="button"
                  aria-label={t('annotate.draw')}
                  title={t('annotate.draw')}
                  onClick={() => {
                    setStageView('screen');
                    setAnnotationTool((cur) => (cur === 'pen' ? 'off' : 'pen'));
                  }}
                  className={`inline-flex h-8 w-8 items-center justify-center rounded-md transition ${
                    annotationTool === 'pen'
                      ? 'bg-accent-soft text-accent-text'
                      : 'text-ink-2 hover:bg-surface-hover hover:text-ink'
                  }`}
                >
                  <PenTool className="h-3.5 w-3.5" />
                </button>
              </>
            )}

            {(annotationTool !== 'off' || annotationStoreRef.current.hasContent()) && (
              <>
                <button
                  type="button"
                  aria-label="Cycle annotation color"
                  title="Cycle annotation color"
                  onClick={() => setAnnotationColorIdx((i) => (i + 1) % ANNOTATION_PALETTE.length)}
                  className="inline-flex h-8 w-7 items-center justify-center rounded-md transition hover:bg-surface-hover"
                >
                  <span
                    className="h-3 w-3 rounded-full ring-1 ring-white/40"
                    style={{ backgroundColor: annotationColor }}
                  />
                </button>
                <button
                  type="button"
                  aria-label={t('annotate.undo')}
                  title={t('annotate.undo')}
                  onClick={handleUndoAnnotation}
                  className="inline-flex h-8 w-7 items-center justify-center rounded-md text-ink-2 transition hover:bg-surface-hover hover:text-ink"
                >
                  <Undo2 className="h-3.5 w-3.5" />
                </button>
                <button
                  type="button"
                  aria-label={t('annotate.clear')}
                  title={t('annotate.clear')}
                  onClick={handleClearAnnotations}
                  className="inline-flex h-8 w-7 items-center justify-center rounded-md text-ink-2 transition hover:bg-danger-soft hover:text-danger-text"
                >
                  <Trash2 className="h-3.5 w-3.5" />
                </button>
              </>
            )}

            {isSomeoneElseSharing && (
              <button
                type="button"
                aria-label="Toggle fit mode"
                title={fitMode === 'fit' ? t('session.nativePixels') : t('session.fitToScreen')}
                onClick={() => setFitMode((m) => (m === 'fit' ? 'native' : 'fit'))}
                className={`inline-flex h-8 w-8 items-center justify-center rounded-md transition ${
                  fitMode === 'native'
                    ? 'bg-accent-soft text-accent-text'
                    : 'text-ink-2 hover:bg-surface-hover hover:text-ink'
                }`}
              >
                <Expand className="h-3.5 w-3.5" />
              </button>
            )}

            <span className="mx-0.5 h-4 w-px bg-line-strong" aria-hidden="true" />

            <button
              type="button"
              aria-label={t('stage.grid')}
              aria-pressed={stageView === 'grid'}
              title={t('stage.grid')}
              onClick={() => setStageView('grid')}
              className={`inline-flex h-8 w-8 items-center justify-center rounded-md transition ${
                stageView === 'grid'
                  ? 'bg-accent-soft text-accent-text'
                  : 'text-ink-2 hover:bg-surface-hover hover:text-ink'
              }`}
            >
              <LayoutGrid className="h-3.5 w-3.5" />
            </button>

            <button
              type="button"
              aria-label={t('stage.spotlight')}
              aria-pressed={stageView === 'spotlight'}
              title={t('stage.spotlight')}
              onClick={() => setStageView('spotlight')}
              className={`inline-flex h-8 w-8 items-center justify-center rounded-md transition ${
                stageView === 'spotlight'
                  ? 'bg-accent-soft text-accent-text'
                  : 'text-ink-2 hover:bg-surface-hover hover:text-ink'
              }`}
            >
              <Focus className="h-3.5 w-3.5" />
            </button>

            {Boolean(activeSharerId) && (
              <button
                type="button"
                aria-label={t('stage.screen')}
                aria-pressed={stageView === 'screen'}
                title={t('stage.screen')}
                onClick={() => setStageView('screen')}
                className={`inline-flex h-8 w-8 items-center justify-center rounded-md transition ${
                  stageView === 'screen'
                    ? 'bg-accent-soft text-accent-text'
                    : 'text-ink-2 hover:bg-surface-hover hover:text-ink'
                }`}
              >
                <Monitor className="h-3.5 w-3.5" />
              </button>
            )}

            {Boolean(activeSharerId) && isSessionRecordingSupported() && (
              <button
                type="button"
                aria-label={isRecording ? t('record.stop') : t('record.start')}
                title={isRecording ? t('record.stop') : t('record.start')}
                onClick={() => void handleToggleRecording()}
                className={`inline-flex h-8 items-center justify-center gap-1.5 rounded-md px-2 text-[11px] font-medium transition ${
                  isRecording
                    ? 'bg-danger-soft text-danger-text'
                    : 'text-ink-2 hover:bg-surface-hover hover:text-ink'
                }`}
              >
                {isRecording ? (
                  <>
                    <Square className="h-3 w-3 fill-current" />
                    <span className="font-mono tabular-nums">
                      {formatRecordingDuration(recordingSec)}
                    </span>
                  </>
                ) : (
                  <CircleDot className="h-3.5 w-3.5" />
                )}
              </button>
            )}

            {Boolean(activeSharerId) && (
              <button
                type="button"
                aria-label={t('shot.capture')}
                title={t('shot.capture')}
                onClick={() => void handleTakeScreenshot()}
                className="inline-flex h-8 w-8 items-center justify-center rounded-md text-ink-2 transition hover:bg-surface-hover hover:text-ink"
              >
                <Camera className="h-3.5 w-3.5" />
              </button>
            )}

            {!isHost && isSomeoneElseSharing && activeSharerId === 'p_host' && (
              <select
                aria-label={t('quality.label')}
                title={t('quality.label')}
                value={rtcSnap.qualityOverride || 'auto'}
                onChange={(e) => handleQualityOverrideChange(e.target.value)}
                className="h-7 rounded border border-line-strong bg-surface px-1.5 text-[11px] font-medium text-ink-2 focus:border-accent focus:outline-none"
              >
                <option value="auto">{t('quality.auto')}</option>
                <option value="ultra">{t('quality.ultra')}</option>
                <option value="high">{t('quality.high')}</option>
                <option value="balanced">{t('quality.balanced')}</option>
                <option value="low">{t('quality.low')}</option>
                <option value="clarity">{t('quality.clarity')}</option>
              </select>
            )}

            <button
              type="button"
              aria-label="Toggle fullscreen"
              title={t('session.fullscreen')}
              onClick={() => void handleFullscreen()}
              className="inline-flex h-8 w-8 items-center justify-center rounded-md text-ink-2 transition hover:bg-surface-hover hover:text-ink"
            >
              <Maximize2 className="h-3.5 w-3.5" />
            </button>

            <span className="mx-0.5 h-4 w-px bg-line-strong" aria-hidden="true" />

            {isHost ? (
              <button
                type="button"
                onClick={() => void handleEndSession()}
                className="inline-flex h-8 items-center justify-center rounded-md bg-danger px-3 text-xs font-semibold text-white transition hover:brightness-110"
              >
                End
              </button>
            ) : (
              onLeaveViewer && (
                <button
                  type="button"
                  onClick={handleLeaveSession}
                  className="inline-flex h-8 items-center justify-center rounded-md bg-danger px-3 text-xs font-semibold text-white transition hover:brightness-110"
                >
                  {t('session.leave')}
                </button>
              )
            )}
          </div>
        </div>

        {/* Collapsible Hairline Right Inspector Rail */}
        {drawer && (
          <aside className="flex h-[44%] min-h-0 w-full shrink-0 flex-col overflow-hidden border-t border-line bg-rail lg:h-full lg:w-[320px] lg:border-t-0 lg:border-l">
            {/* Segmented Inspector Icon Bar */}
            <div
              role="tablist"
              aria-label="Session inspector"
              className="grid shrink-0 gap-1 border-b border-line p-1.5"
              style={{ gridTemplateColumns: `repeat(${inspectorTabs.length}, minmax(0, 1fr))` }}
            >
              {inspectorTabs.map((tab) => {
                const Icon = tab.icon;
                const active = drawer === tab.id;
                return (
                  <button
                    key={tab.id}
                    type="button"
                    role="tab"
                    aria-selected={active}
                    aria-label={tab.label}
                    title={tab.label}
                    onClick={() => {
                      setDrawer(tab.id);
                      if (tab.id === 'activity') setUnreadActivity(0);
                    }}
                    className={`relative inline-flex h-8 items-center justify-center rounded-md transition ${
                      active
                        ? 'bg-surface-active text-ink'
                        : 'text-ink-3 hover:bg-surface hover:text-ink'
                    }`}
                  >
                    <Icon className="h-4 w-4" />
                    {tab.badge && (
                      <span className="absolute top-1.5 right-2 h-1.5 w-1.5 rounded-full bg-warn" />
                    )}
                  </button>
                );
              })}
            </div>

            {drawer === 'people' && (
              <div className="flex-1 space-y-4 overflow-y-auto p-3.5">
                <div className="flex items-center justify-between">
                  <h3 className="text-xs font-semibold text-ink">People &amp; Remote Control</h3>
                  <span className="font-mono text-[11px] text-ink-3">
                    {roomMembers.length} {roomMembers.length === 1 ? 'member' : 'members'}
                  </span>
                </div>

                {/* Screen Share & Control Status Summary */}
                <div className="space-y-2 rounded-lg border border-line bg-inset p-2.5 text-[11.5px]">
                  <div className="flex items-center justify-between gap-2">
                    <span className="font-medium text-ink">
                      {isMeSharing
                        ? 'You are sharing your screen'
                        : isSomeoneElseSharing
                          ? `${activeSharerName} is sharing`
                          : 'No screen shared'}
                    </span>
                    <button
                      type="button"
                      disabled={shareStarting}
                      onClick={() =>
                        isMeSharing
                          ? handleStopMyScreenShare(true)
                          : void handleStartMyScreenShare()
                      }
                      className={`inline-flex h-6 items-center gap-1 rounded px-2 text-[11px] font-medium transition disabled:opacity-50 ${
                        isMeSharing
                          ? 'bg-danger-soft text-danger-text hover:bg-danger/20'
                          : 'bg-accent text-accent-ink hover:bg-accent-hover'
                      }`}
                    >
                      {isMeSharing ? 'Stop Share' : 'Share Screen'}
                    </button>
                  </div>
                  <p className="text-[11px] leading-relaxed text-ink-3">
                    {isMeSharing
                      ? 'Grant or revoke mouse & keyboard control to any member below, or click Stop Share anytime.'
                      : 'Any member can share their screen and allow remote control in either direction without rejoining.'}
                  </p>
                </div>

                {/* Local Computer's Remote Input Engine Status (Host A OR Desktop Member B) */}
                {(isHost || localDaemonStatus !== null) && (
                  <div className="border-y border-line py-2.5 text-[11.5px]">
                    <div className="flex items-center justify-between">
                      <span className="font-medium text-ink">This Computer’s Control Engine</span>
                      <span
                        className={`inline-flex items-center gap-1.5 font-mono text-[10.5px] ${
                          localInputReady ? 'text-live-text' : 'text-warn-text'
                        }`}
                      >
                        <span
                          className={`h-1.5 w-1.5 rounded-full ${
                            localInputReady ? 'bg-live' : 'bg-warn'
                          }`}
                        />
                        {localInputReady ? 'Ready' : 'Setup Needed'}
                      </span>
                    </div>
                    <p className="mt-1 font-mono text-[10.5px] text-ink-3">
                      {inputBackend || 'native'}
                      {isHost && roomStats?.injected_events
                        ? ` · ${roomStats.injected_events} events`
                        : ''}
                    </p>
                    {!localInputReady && inputHint && (
                      <div className="mt-1.5 space-y-1.5">
                        <p className="text-warn-text">{inputHint}</p>
                        <button
                          type="button"
                          onClick={() =>
                            void api.openSystemSettings('accessibility').catch(() => {})
                          }
                          className="inline-flex h-6 items-center gap-1 rounded border border-warn/40 bg-warn-soft px-2 text-[10.5px] font-medium text-warn-text transition hover:bg-warn/25"
                        >
                          Open Accessibility Settings
                        </button>
                      </div>
                    )}
                    {isHost && roomStats?.last_input_error && (
                      <p className="mt-1 text-danger-text">
                        Last error: {roomStats.last_input_error}
                      </p>
                    )}
                  </div>
                )}

                {/* Host Meeting Join Code Setting (toggleable live inside the room) */}
                {isHost && hostRoom && !isDirectRemote && (
                  <div className="space-y-2 rounded-lg border border-line bg-inset p-2.5 text-[11.5px]">
                    <div className="flex items-center justify-between gap-2">
                      <div className="flex items-center gap-1.5">
                        {requirePin ? (
                          <Lock className="h-3.5 w-3.5 text-live-text" />
                        ) : (
                          <LockOpen className="h-3.5 w-3.5 text-warn-text" />
                        )}
                        <span className="font-medium text-ink">Require Join Code</span>
                      </div>
                      <button
                        type="button"
                        role="switch"
                        aria-checked={requirePin}
                        disabled={togglingPin}
                        onClick={() => void handleToggleRequirePin()}
                        className={`relative inline-flex h-5 w-9 shrink-0 items-center rounded-full border transition disabled:opacity-50 ${
                          requirePin
                            ? 'border-accent bg-accent'
                            : 'border-line-strong bg-surface-active'
                        }`}
                      >
                        <span
                          className={`inline-block h-3.5 w-3.5 rounded-full bg-white shadow transition-transform ${
                            requirePin ? 'translate-x-4' : 'translate-x-0.5'
                          }`}
                        />
                      </button>
                    </div>
                    <p className="text-[10.5px] leading-relaxed text-ink-3">
                      {requirePin
                        ? `Guests must enter code ${formattedPin} (or use your invite link) before waiting for your approval.`
                        : 'Join code is off — anyone with your invite link can knock without typing a 6-digit code.'}
                    </p>
                  </div>
                )}

                {roomMembers.length <= 1 ? (
                  <p className="text-xs text-ink-3">
                    {isHost
                      ? 'Copy the invite link or QR code above to bring others into this meeting.'
                      : 'Connected to the meeting.'}
                  </p>
                ) : (
                  <div className="space-y-2">
                    {roomMembers.map((member) => {
                      const isSelf = member.id === myActorId;
                      const isMemberHost = member.id === 'p_host' || member.role === 'host';
                      const isMemberSharing = activeSharerId === member.id;
                      const hasControlOfMyScreen =
                        isMeSharing && myGrantedControllers.includes(member.id);
                      const isControllingActive =
                        Boolean(activeSharerId) && activeSharerGrants.includes(member.id);
                      const micOn = isSelf ? meetLocal.micOn : Boolean(member.mic_on);
                      const camOn = isSelf ? meetLocal.camOn : Boolean(member.cam_on);
                      const avatarColor = defaultActorColor(member.id);

                      return (
                        <div
                          key={member.id}
                          className="space-y-2.5 rounded-lg border border-line bg-surface/65 p-2.5 text-xs transition hover:border-line-strong"
                        >
                          <div className="flex items-center justify-between gap-2.5">
                            <div className="flex min-w-0 items-center gap-2.5">
                              <div
                                className="relative flex h-8 w-8 shrink-0 items-center justify-center rounded-full border text-[11px] font-semibold tracking-tight text-white"
                                style={{
                                  backgroundColor: `${avatarColor}28`,
                                  borderColor: `${avatarColor}88`,
                                  color: avatarColor,
                                }}
                              >
                                {participantInitials(member.display_name)}
                                <span
                                  className={`absolute -right-0.5 -bottom-0.5 h-2.5 w-2.5 rounded-full border-2 border-rail ${
                                    isMemberSharing
                                      ? 'bg-accent'
                                      : isControllingActive
                                        ? 'bg-warn'
                                        : 'bg-live'
                                  }`}
                                />
                              </div>
                              <div className="min-w-0">
                                <div className="flex items-center gap-1.5">
                                  <span className="truncate font-semibold text-ink">
                                    {member.display_name}
                                  </span>
                                  {isSelf && (
                                    <span className="shrink-0 text-[10.5px] font-normal text-ink-3">
                                      (You)
                                    </span>
                                  )}
                                  {isMemberHost && (
                                    <span className="shrink-0 rounded-full border border-accent-border bg-accent-soft px-1.5 py-0.2 text-[9.5px] font-semibold text-accent-text">
                                      Host
                                    </span>
                                  )}
                                </div>
                                <div className="mt-0.5 flex items-center gap-2 text-[10.5px] text-ink-3">
                                  <span className="inline-flex items-center gap-1">
                                    {isMemberSharing
                                      ? 'Sharing screen'
                                      : isControllingActive
                                        ? 'Controlling screen'
                                        : 'In Call'}
                                  </span>
                                  <span aria-hidden="true">·</span>
                                  <span
                                    title={micOn ? 'Microphone on' : 'Microphone muted'}
                                    className={micOn ? 'text-live-text' : 'text-ink-3'}
                                  >
                                    {micOn ? (
                                      <Mic className="h-3 w-3" />
                                    ) : (
                                      <MicOff className="h-3 w-3" />
                                    )}
                                  </span>
                                  <span
                                    title={camOn ? 'Camera on' : 'Camera off'}
                                    className={camOn ? 'text-live-text' : 'text-ink-3'}
                                  >
                                    {camOn ? (
                                      <Video className="h-3 w-3" />
                                    ) : (
                                      <VideoOff className="h-3 w-3" />
                                    )}
                                  </span>
                                </div>
                              </div>
                            </div>
                          </div>

                          {!isSelf && (
                            <div className="flex flex-wrap items-center gap-1.5 border-t border-line/70 pt-2">
                              {isMeSharing && myCanBeControlled && (
                                <button
                                  type="button"
                                  disabled={busyId === member.id}
                                  onClick={() =>
                                    void handleToggleControl(member.id, !hasControlOfMyScreen)
                                  }
                                  className={`inline-flex h-7 flex-1 items-center justify-center gap-1.5 rounded-md border px-2 text-[11px] font-medium transition ${
                                    hasControlOfMyScreen
                                      ? 'border-warn/40 bg-warn-soft text-warn-text hover:brightness-105'
                                      : 'ta-control-shadow border-line-strong bg-canvas text-ink hover:bg-surface-hover'
                                  }`}
                                >
                                  <MousePointer2 className="h-3 w-3" />
                                  {hasControlOfMyScreen ? 'Stop Control' : 'Allow Control'}
                                </button>
                              )}

                              {isMemberSharing && activeSharerCanControl && !canControl && (
                                <button
                                  type="button"
                                  disabled={controlReqSent}
                                  onClick={() => {
                                    if (activeRtcClient?.requestControl(member.id)) {
                                      setControlReqSent(true);
                                      setNotice(
                                        `Asked ${member.display_name} for remote mouse & keyboard control.`,
                                      );
                                    }
                                  }}
                                  className="ta-primary-shadow inline-flex h-7 flex-1 items-center justify-center gap-1.5 rounded-md bg-accent px-2 text-[11px] font-medium text-accent-ink transition hover:bg-accent-hover disabled:opacity-60"
                                >
                                  <MousePointer2 className="h-3 w-3" />
                                  {controlReqSent ? 'Requested…' : 'Request Control'}
                                </button>
                              )}

                              {isHost && !isMemberHost && (
                                <button
                                  type="button"
                                  disabled={busyId === member.id}
                                  onClick={() => void handleRevoke(member.id)}
                                  className="inline-flex h-7 items-center gap-1 rounded-md border border-danger/25 bg-danger-soft/50 px-2.5 text-[11px] font-medium text-danger-text transition hover:bg-danger-soft disabled:opacity-50"
                                >
                                  <UserX className="h-3 w-3" />
                                  Remove
                                </button>
                              )}
                            </div>
                          )}
                        </div>
                      );
                    })}
                  </div>
                )}
              </div>
            )}

            {drawer === 'activity' && (
              <section
                aria-label="Chat and files panel"
                onDragOver={handleStageDragOver}
                onDragLeave={handleStageDragLeave}
                onDrop={handleStageDrop}
                className="flex min-h-0 flex-1 flex-col overflow-hidden"
              >
                <div className="flex shrink-0 items-center justify-between border-b border-line px-3.5 py-2.5">
                  <h3 className="text-xs font-semibold text-ink">Chat &amp; Files</h3>
                  {autoClipboardActive ? (
                    <span
                      title="OS clipboard automatically syncs both ways while remote control is active"
                      className="inline-flex items-center gap-1 rounded-full border border-live/30 bg-live-soft px-2 py-0.5 font-mono text-[9.5px] font-medium text-live-text"
                    >
                      <span className="h-1.5 w-1.5 rounded-full bg-live" />
                      Auto-Clipboard
                    </span>
                  ) : (
                    <span className="font-mono text-[10px] text-ink-3">E2EE · SHA-256</span>
                  )}
                </div>

                <input
                  ref={fileInputRef}
                  type="file"
                  multiple
                  className="hidden"
                  onChange={(e) => {
                    if (e.target.files && e.target.files.length > 0) {
                      addPendingFiles(e.target.files);
                    }
                    e.target.value = '';
                    chatInputRef.current?.focus();
                  }}
                />

                {/* Unified Chronological Feed: Chat Messages + Shared Files & Inline Media */}
                <div className="min-h-0 flex-1 space-y-2.5 overflow-y-auto px-3.5 py-3">
                  {unifiedFeed.length === 0 ? (
                    <div className="rounded-lg border border-dashed border-line-strong bg-inset/60 px-4 py-6 text-center text-xs text-ink-3">
                      <p className="font-medium text-ink-2">
                        Chat, paste images/text, or drop files here
                      </p>
                      <p className="mt-1 text-[11px]">
                        Press Ctrl+V / Cmd+V in the box below to send copied text or screenshots.
                      </p>
                    </div>
                  ) : (
                    unifiedFeed.map((item) => {
                      if (item.kind === 'chat') {
                        const m = item.msg;
                        const isSelf = isHost
                          ? m.sender_id === 'p_host'
                          : m.sender_id === viewerParticipantId;
                        return (
                          <div key={item.id} className="space-y-0.5 text-xs">
                            <div className="flex items-baseline justify-between gap-2">
                              <span
                                className={`font-semibold ${
                                  isSelf ? 'text-accent-text' : 'text-ink'
                                }`}
                              >
                                {m.sender_name}
                                {isSelf ? ' (You)' : ''}
                              </span>
                              <span className="font-mono text-[10px] text-ink-3">
                                {formatTime(m.sent_at)}
                              </span>
                            </div>
                            <p className="whitespace-pre-wrap break-words leading-relaxed text-ink-2">
                              {m.body}
                            </p>
                          </div>
                        );
                      }

                      const tr = item.tr;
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
                      const isInlineImage =
                        tr.status === 'completed' &&
                        /^image\/(png|jpe?g|gif|webp|avif)$/i.test(tr.mime_type || '');
                      const canCancel =
                        (tr.status === 'offered' ||
                          tr.status === 'approved' ||
                          tr.status === 'in_progress') &&
                        (isHost || tr.sender_peer_id === viewerParticipantId);

                      return (
                        <div
                          key={item.id}
                          className="space-y-2 rounded-lg border border-line-strong bg-surface p-2.5 text-xs"
                        >
                          {isInlineImage && (
                            <a
                              href={downloadHref}
                              target="_blank"
                              rel="noreferrer"
                              className="block overflow-hidden rounded-md border border-line bg-inset"
                            >
                              <img
                                src={downloadHref}
                                alt={tr.safe_file_name}
                                loading="lazy"
                                className="max-h-44 w-full object-contain"
                              />
                            </a>
                          )}

                          <div className="flex items-start justify-between gap-2">
                            <div className="min-w-0">
                              <div className="flex items-center gap-1.5">
                                {isInlineImage ? (
                                  <ImageIcon className="h-3 w-3 shrink-0 text-accent-text" />
                                ) : (
                                  <FileUp className="h-3 w-3 shrink-0 text-accent-text" />
                                )}
                                <p className="truncate font-mono text-[11px] font-medium text-ink">
                                  {tr.safe_file_name}
                                </p>
                              </div>
                              <p className="mt-0.5 text-[10.5px] text-ink-3">
                                {formatSize(tr.size_bytes)}
                                {tr.sender_name ? ` · ${tr.sender_name}` : ''}
                                {' · '}
                                <span
                                  className={
                                    tr.status === 'completed' ? 'text-live-text' : 'text-ink-2'
                                  }
                                >
                                  {tr.status === 'completed'
                                    ? 'Verified'
                                    : tr.status === 'in_progress'
                                      ? `${pct}%`
                                      : tr.status === 'offered'
                                        ? 'Waiting approval'
                                        : tr.status}
                                </span>
                              </p>
                            </div>
                            <div className="flex shrink-0 items-center gap-1">
                              {tr.status === 'completed' && (
                                <a
                                  href={downloadHref}
                                  download={tr.safe_file_name}
                                  className="ta-control-shadow inline-flex h-6 items-center gap-1 rounded border border-line-strong bg-canvas px-2 text-[11px] font-medium text-ink hover:bg-surface-hover"
                                >
                                  <Download className="h-3 w-3" />
                                  Save
                                </a>
                              )}
                              {canCancel && (
                                <button
                                  type="button"
                                  aria-label="Cancel transfer"
                                  onClick={() => void handleCancelTransfer(tr.id)}
                                  className="rounded p-1 text-ink-3 hover:bg-danger-soft hover:text-danger-text"
                                >
                                  <X className="h-3 w-3" />
                                </button>
                              )}
                            </div>
                          </div>

                          {(tr.status === 'in_progress' || tr.status === 'approved') && (
                            <div className="h-1 w-full overflow-hidden rounded-full bg-surface-active">
                              <div
                                className="h-full bg-accent transition-all"
                                style={{ width: `${pct}%` }}
                              />
                            </div>
                          )}

                          {isHost && tr.status === 'offered' && (
                            <div className="flex items-center gap-1.5 pt-0.5">
                              <button
                                type="button"
                                onClick={() => void handleHostTransferDecision(tr.id, true)}
                                className="ta-primary-shadow h-6 flex-1 rounded bg-accent text-[11px] font-medium text-accent-ink hover:bg-accent-hover"
                              >
                                Accept File
                              </button>
                              <button
                                type="button"
                                onClick={() => void handleHostTransferDecision(tr.id, false)}
                                className="h-6 flex-1 rounded text-[11px] text-danger-text hover:bg-danger-soft"
                              >
                                Decline
                              </button>
                            </div>
                          )}
                        </div>
                      );
                    })
                  )}
                  <div ref={chatEndRef} />
                </div>

                {/* WhatsApp-Style Multi-Line Chat Composer with Built-In Media Attach & Long-Text File Auto-Conversion */}
                <form
                  onSubmit={(e) => void handleSendChat(e)}
                  className="shrink-0 space-y-2 border-t border-line bg-rail/95 px-2.5 pt-2 pb-2.5"
                >
                  {pendingAttachments.length > 0 && (
                    <div className="flex flex-col gap-1.5">
                      {pendingAttachments.map((att) => (
                        <div
                          key={att.id}
                          className="flex items-center justify-between gap-2 rounded-xl border border-line-strong bg-surface px-2.5 py-1.5 text-[11px] shadow-xs"
                        >
                          <div className="flex min-w-0 items-center gap-2">
                            {att.previewUrl ? (
                              <img
                                src={att.previewUrl}
                                alt={att.file.name}
                                className="h-9 w-9 shrink-0 rounded-lg border border-line object-cover"
                              />
                            ) : att.convertedFromPaste ? (
                              <div className="flex h-9 w-9 shrink-0 items-center justify-center rounded-lg border border-accent-border/60 bg-accent-soft text-accent-text">
                                <FileText className="h-4 w-4" />
                              </div>
                            ) : (
                              <div className="flex h-9 w-9 shrink-0 items-center justify-center rounded-lg border border-line bg-inset text-accent-text">
                                <FileUp className="h-4 w-4" />
                              </div>
                            )}
                            <div className="min-w-0">
                              <p className="truncate font-mono text-[11px] font-semibold text-ink">
                                {att.file.name}
                              </p>
                              <p className="text-[10px] text-ink-3">
                                {formatSize(att.file.size)}
                                {att.convertedFromPaste && att.lineCount
                                  ? ` · ${att.lineCount} lines (auto-converted)`
                                  : ''}
                              </p>
                            </div>
                          </div>
                          <div className="flex shrink-0 items-center gap-1">
                            {att.convertedFromPaste && att.rawText && (
                              <button
                                type="button"
                                onClick={() => keepConvertedPasteAsInlineText(att)}
                                className="rounded-md border border-line-strong bg-canvas px-1.5 py-0.5 text-[10px] font-medium text-ink-2 transition hover:bg-surface-hover hover:text-ink"
                              >
                                As text
                              </button>
                            )}
                            <button
                              type="button"
                              aria-label={`Remove ${att.file.name}`}
                              onClick={() => removePendingAttachment(att.id)}
                              className="rounded-full p-1 text-ink-3 transition hover:bg-danger-soft hover:text-danger-text"
                            >
                              <X className="h-3.5 w-3.5" />
                            </button>
                          </div>
                        </div>
                      ))}
                    </div>
                  )}

                  {uploadingName && (
                    <p className="truncate px-1 font-mono text-[10.5px] text-accent-text">
                      Sending {uploadingName}…
                    </p>
                  )}

                  <div className="flex items-end gap-1.5 rounded-2xl border border-line-strong bg-surface px-2 py-1.5 shadow-xs transition focus-within:border-accent/80 focus-within:ring-2 focus-within:ring-accent/15">
                    <button
                      type="button"
                      disabled={Boolean(uploadingName)}
                      onClick={() => fileInputRef.current?.click()}
                      aria-label="Attach photos, videos, or files"
                      title="Attach photos, videos, or files"
                      className="inline-flex h-8 w-8 shrink-0 items-center justify-center rounded-full text-ink-2 transition hover:bg-surface-hover hover:text-ink disabled:opacity-45"
                    >
                      <Plus className="h-4 w-4" />
                    </button>

                    <textarea
                      ref={chatInputRef}
                      rows={1}
                      value={chatDraft}
                      onChange={(e) => {
                        setChatDraft(e.target.value);
                        resizeChatInput(e.target);
                      }}
                      onPaste={handleChatPaste}
                      onKeyDown={(e) => {
                        if (e.key === 'Enter' && !e.shiftKey) {
                          e.preventDefault();
                          void handleSendChat();
                        }
                      }}
                      placeholder="Type a message…"
                      className="max-h-32 min-h-[34px] flex-1 resize-none bg-transparent py-1.5 text-[12.5px] leading-snug text-ink placeholder:text-ink-3 focus:outline-none"
                    />

                    <button
                      type="submit"
                      disabled={
                        chatSending ||
                        Boolean(uploadingName) ||
                        (!chatDraft.trim() && pendingAttachments.length === 0)
                      }
                      aria-label="Send message"
                      title="Send (Enter)"
                      className="ta-primary-shadow inline-flex h-8 w-8 shrink-0 items-center justify-center rounded-full bg-accent text-accent-ink transition hover:scale-[1.03] hover:bg-accent-hover disabled:scale-100 disabled:opacity-40"
                    >
                      <Send className="h-3.5 w-3.5" />
                    </button>
                  </div>
                </form>
              </section>
            )}

            {drawer === 'capture' && isHost && (
              <div className="flex-1 overflow-y-auto p-3.5">
                <NativeCapturePanel />
              </div>
            )}

            {drawer === 'meet' && (
              <div className="flex-1 overflow-y-auto p-3.5">
                <div className="mb-3 flex items-center justify-between">
                  <h3 className="text-xs font-semibold text-ink">Meet Call</h3>
                  <span className="font-mono text-[10.5px] text-ink-3">Mini-SFU</span>
                </div>
                <MeetStatusPanel
                  roomId={activeRoomId}
                  auth={
                    !isHost && viewerParticipantId && viewerToken
                      ? { participantId: viewerParticipantId, token: viewerToken }
                      : undefined
                  }
                  selfLabel={
                    isHost
                      ? (hostRoom?.host_name ?? 'Host')
                      : viewerSession?.displayName || 'Viewer'
                  }
                  localMeet={meetLocal}
                  remotePeers={meetPeers}
                  onToggleMic={handleToggleMeetMic}
                  onToggleCam={handleToggleMeetCam}
                  onLeaveMeet={handleLeaveMeet}
                  noiseMode={noiseMode}
                  noiseSupported={isNoiseSuppressionSupported()}
                  onNoiseModeChange={handleNoiseModeChange}
                  cleanIncoming={cleanIncomingVoice}
                  onToggleCleanIncoming={handleToggleCleanIncoming}
                  isHost={isHost}
                  onMicDeviceChange={handleMicDeviceChange}
                  onCamDeviceChange={handleCamDeviceChange}
                  speakerDeviceId={speakerDeviceId}
                  onSpeakerDeviceChange={setSpeakerDeviceId}
                  pttEnabled={pttEnabled}
                  pttActive={pttActive}
                  onTogglePtt={handleTogglePtt}
                  onPttPressChange={handlePttPressChange}
                />
              </div>
            )}

            {/* Clipboard is merged into the unified 'activity' section above */}
          </aside>
        )}
      </div>

      {/* Persistent hidden audio playback for remote Meet voice streams even when drawer is closed */}
      <MeetAudioRenderer
        peers={meetPeers}
        cleanIncoming={cleanIncomingVoice}
        speakerDeviceId={speakerDeviceId}
      />

      {/* Keyboard Shortcuts Reference Modal (`?`) */}
      <ShortcutSheetDialog
        open={shortcutsOpen}
        isHost={isHost}
        onClose={() => setShortcutsOpen(false)}
      />

      {/* Host QR Invite Dialog */}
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
            className="absolute inset-0 bg-black/70 backdrop-blur-xs"
          />
          <div className="ta-dock-shadow relative z-10 w-full max-w-sm space-y-4 rounded-xl border border-line-strong bg-rail p-5">
            <div className="flex items-center justify-between">
              <h3 className="text-sm font-semibold text-ink">Scan to Join Session</h3>
              <button
                type="button"
                onClick={() => setQrOpen(false)}
                className="rounded p-1 text-ink-3 hover:bg-surface hover:text-ink"
              >
                <X className="h-4 w-4" />
              </button>
            </div>

            {shareIpUrl && (
              <div className="grid grid-cols-2 gap-1 rounded-md border border-line bg-inset p-0.5 text-xs">
                <button
                  type="button"
                  onClick={() => setQrMode('dns')}
                  className={`h-7 rounded-[4px] font-medium transition ${
                    qrMode === 'dns' ? 'bg-surface-active text-ink' : 'text-ink-2 hover:text-ink'
                  }`}
                >
                  MagicDNS (HTTPS)
                </button>
                <button
                  type="button"
                  onClick={() => setQrMode('ip')}
                  className={`h-7 rounded-[4px] font-medium transition ${
                    qrMode === 'ip' ? 'bg-surface-active text-ink' : 'text-ink-2 hover:text-ink'
                  }`}
                >
                  Direct IP
                </button>
              </div>
            )}

            <div className="flex justify-center rounded-lg border border-line bg-white p-4">
              {qrSvg ? (
                <svg
                  viewBox={`0 0 ${qrSvg.viewBoxSize} ${qrSvg.viewBoxSize}`}
                  className="h-52 w-52"
                  shapeRendering="crispEdges"
                  role="img"
                  aria-label="Session invite QR code"
                >
                  <rect width={qrSvg.viewBoxSize} height={qrSvg.viewBoxSize} fill="#ffffff" />
                  <path d={qrSvg.path} fill="#0a0b0d" />
                </svg>
              ) : (
                <p className="py-12 text-xs text-ink-3">URL too long for QR code</p>
              )}
            </div>

            {requirePin ? (
              <div className="flex items-center justify-between border-y border-line py-2 text-xs">
                <span className="text-ink-2">Join Code</span>
                <div className="flex items-center gap-2">
                  <span className="font-mono text-base font-semibold tracking-widest text-ink">
                    {formattedPin}
                  </span>
                  <button
                    type="button"
                    onClick={() => void handleCopy('qr-pin', hostRoom.pin ?? '')}
                    className="inline-flex h-6 items-center gap-1 rounded border border-line-strong bg-surface px-2 text-[11px] font-medium text-ink-2 hover:text-ink"
                  >
                    {copiedKey === 'qr-pin' ? (
                      <Check className="h-3 w-3 text-live-text" />
                    ) : (
                      <Copy className="h-3 w-3" />
                    )}
                    {copiedKey === 'qr-pin' ? 'Copied' : 'Copy Code'}
                  </button>
                </div>
              </div>
            ) : (
              <div className="flex items-center justify-between border-y border-line py-2 text-xs">
                <span className="text-ink-2">Join Code</span>
                <span className="font-medium text-warn-text">Not required (link only)</span>
              </div>
            )}

            <div className="flex items-center gap-2">
              <input
                type="text"
                readOnly
                value={activeQrUrl}
                className="h-8 flex-1 truncate rounded-md border border-line-strong bg-inset px-2.5 font-mono text-[11px] text-ink-2"
              />
              <button
                type="button"
                onClick={() => void handleCopy('qr-url', activeQrUrl)}
                className="ta-primary-shadow inline-flex h-8 items-center gap-1 rounded-md bg-accent px-3 text-xs font-medium text-accent-ink hover:bg-accent-hover"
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
      {/* Animated Countdown Overlay when Host Ends the Meeting or Session */}
      {roomClosedState && (
        <div
          role="dialog"
          aria-modal="true"
          aria-label="Meeting ended"
          className="fixed inset-0 z-50 flex items-center justify-center bg-black/75 p-4 backdrop-blur-sm"
        >
          <div className="ta-dock-shadow w-full max-w-sm space-y-5 rounded-2xl border border-line-strong bg-rail p-6 text-center">
            <div className="relative mx-auto flex h-16 w-16 items-center justify-center">
              <svg className="h-16 w-16 -rotate-90" viewBox="0 0 64 64" aria-hidden="true">
                <circle
                  cx="32"
                  cy="32"
                  r="27"
                  fill="none"
                  stroke="currentColor"
                  strokeWidth="4"
                  className="text-surface-active"
                />
                <circle
                  cx="32"
                  cy="32"
                  r="27"
                  fill="none"
                  stroke="currentColor"
                  strokeWidth="4"
                  strokeLinecap="round"
                  strokeDasharray={169.65}
                  strokeDashoffset={169.65 * (1 - Math.max(0, roomClosedState.secondsLeft) / 3)}
                  className="text-accent transition-all duration-700 ease-linear"
                />
              </svg>
              <span className="absolute font-mono text-xl font-bold text-ink">
                {roomClosedState.secondsLeft}
              </span>
            </div>

            <div className="space-y-1.5">
              <h3 className="text-[15px] font-semibold text-ink">Session Ended</h3>
              <p className="text-xs leading-relaxed text-ink-2">{roomClosedState.reason}</p>
              <p className="font-mono text-[11px] text-ink-3">
                Closing automatically in {roomClosedState.secondsLeft}s…
              </p>
            </div>

            <button
              type="button"
              onClick={() => {
                if (onLeaveViewer) {
                  onLeaveViewer();
                } else {
                  onBackHome?.();
                }
              }}
              className="ta-primary-shadow inline-flex h-9 w-full items-center justify-center rounded-lg bg-accent px-4 text-xs font-semibold text-accent-ink transition hover:bg-accent-hover"
            >
              Return Now
            </button>
          </div>
        </div>
      )}
    </div>
  );
}
