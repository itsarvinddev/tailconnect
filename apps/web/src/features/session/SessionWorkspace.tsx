import type {
  AnnotationEvent,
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
  Camera,
  Check,
  CircleDot,
  ClipboardCheck,
  ClipboardPaste,
  Copy,
  Crosshair,
  Download,
  Expand,
  FileUp,
  Focus,
  FolderSync,
  Keyboard,
  LayoutGrid,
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
import { AnnotationCanvas } from '../../components/session/AnnotationCanvas';
import { ShortcutSheetDialog } from '../../components/session/ShortcutSheetDialog';
import { ThemeSwitcher } from '../../components/ThemeSwitcher';
import { RemoteTouchLayer } from '../../components/touch/RemoteTouchLayer';
import { ANNOTATION_PALETTE, AnnotationStore, type AnnotationTool } from '../../lib/annotations';
import { ApiError, api } from '../../lib/api';
import { applyAudioSinkId, loadPreferredDevices } from '../../lib/audio/devices';
import {
  isNoiseSuppressionSupported,
  loadIncomingDenoiseEnabled,
  loadNoiseSuppressionMode,
  type NoiseSuppressionMode,
  saveIncomingDenoiseEnabled,
} from '../../lib/audio/noiseSuppression';
import { loadPttEnabled, savePttEnabled, shouldHandlePttKey } from '../../lib/audio/ptt';
import {
  browserButtonToProtocol,
  browserKeyToHID,
  extractModifiers,
  normalizePointerInViewport,
} from '../../lib/hid';
import { useI18n } from '../../lib/i18n';
import { resolveParticipantLabel } from '../../lib/meet';
import type { MeetStageParticipant, StageViewMode } from '../../lib/meetLayout';
import { generateQRMatrix, qrMatrixToSVG } from '../../lib/qrcode';
import {
  formatRecordingDuration,
  isSessionRecordingSupported,
  type RecordingResult,
  SessionRecorder,
  triggerRecordingDownload,
} from '../../lib/recorder';
import { captureVideoScreenshot } from '../../lib/screenshot';
import { resolveSessionShortcut } from '../../lib/shortcuts';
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

  // Collaborative live screen annotation & laser pointer state
  const annotationStoreRef = useRef<AnnotationStore>(new AnnotationStore());
  const [annotationRevision, setAnnotationRevision] = useState(0);
  const [annotationTool, setAnnotationTool] = useState<AnnotationTool>('off');
  const [annotationColorIdx, setAnnotationColorIdx] = useState(0);
  const annotationColor = ANNOTATION_PALETTE[annotationColorIdx % ANNOTATION_PALETTE.length];

  const applyIncomingAnnotation = useCallback((ev: AnnotationEvent) => {
    annotationStoreRef.current.applyEvent(ev);
    setAnnotationRevision((r) => r + 1);
  }, []);

  const handleEmitAnnotation = useCallback(
    (ev: AnnotationEvent) => {
      if (ev.kind === 'stroke_start' || ev.kind === 'undo' || ev.kind === 'clear') {
        setAnnotationRevision((r) => r + 1);
      }
      const target = isHost ? hostMeetRef.current : rtcRef.current;
      target?.sendAnnotation(ev);
    },
    [isHost],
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
      onAnnotation: applyIncomingAnnotation,
    });
    hostMeetRef.current = meetClient;
    meetClient.connect();
    return () => {
      meetClient.disconnect();
      hostMeetRef.current = null;
      setMeetPeers([]);
      setMeetLocal(INITIAL_MEET_LOCAL);
    };
  }, [isHost, hostRoomId, hostRoomToken, applyIncomingAnnotation]);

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

  // Stage layout (Screen / Meet Gallery Grid / Meet Spotlight)
  const [stageView, setStageView] = useState<StageViewMode>('screen');
  const [pinnedMeetId, setPinnedMeetId] = useState<string | null>(null);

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

    const screenStream = isHost
      ? hostPreviewStream
      : ((remoteVideoRef.current?.srcObject as MediaStream | null) ?? null);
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
    hostPreviewStream,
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

  const stageParticipants = useMemo<MeetStageParticipant[]>(() => {
    const list: MeetStageParticipant[] = [];
    const selfActive = meetLocal.joined || meetLocal.micOn || meetLocal.camOn;
    if (selfActive) {
      list.push({
        id: isHost ? 'p_host' : viewerParticipantId || 'self',
        label: isHost
          ? `${hostRoom?.host_name ?? 'Host'} (Host)`
          : viewerSession?.displayName || 'Viewer',
        stream: meetLocal.localStream,
        hasVideo: meetLocal.camOn,
        hasAudio: meetLocal.micOn,
        isSelf: true,
      });
    }
    for (const peer of meetPeers) {
      list.push({
        id: peer.peerId,
        label: resolveParticipantLabel(peer.peerId, hostRoom?.participants),
        stream: peer.stream,
        hasVideo: peer.hasVideo,
        hasAudio: peer.hasAudio,
      });
    }
    return list;
  }, [
    isHost,
    hostRoom?.host_name,
    hostRoom?.participants,
    viewerParticipantId,
    viewerSession?.displayName,
    meetLocal.joined,
    meetLocal.micOn,
    meetLocal.camOn,
    meetLocal.localStream,
    meetPeers,
  ]);

  const handleTogglePin = useCallback((id: string) => {
    setPinnedMeetId((cur) => (cur === id ? null : id));
    setStageView('spotlight');
  }, []);

  const handleTakeScreenshot = useCallback(async () => {
    const videoEl = isHost ? hostVideoRef.current : remoteVideoRef.current;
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
  }, [isHost, hostRoom?.title, t]);

  const handleQualityOverrideChange = useCallback((profile: string) => {
    rtcRef.current?.requestQualityOverride(profile);
  }, []);

  // Push-to-Talk (Spacebar hold) + Safe Session Keyboard Shortcuts (`?` cheat sheet).
  // Automatically pauses whenever typing in inputs or when viewer remote HID control is active.
  const remoteControlKeyCapture =
    !isHost &&
    rtcSnap.connectionState === 'connected' &&
    rtcSnap.inputGranted &&
    stageView === 'screen' &&
    annotationTool === 'off';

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

  // Reset annotations & stage view cleanly when switching rooms.
  useEffect(() => {
    if (!activeRoomId) return;
    annotationStoreRef.current.applyEvent({ kind: 'clear' });
    setAnnotationRevision((r) => r + 1);
    setAnnotationTool('off');
    setStageView('screen');
    setPinnedMeetId(null);
  }, [activeRoomId]);

  // Route viewer remote desktop <video> audio to selected speaker when setSinkId is supported.
  useEffect(() => {
    if (isHost) return;
    void applyAudioSinkId(remoteVideoRef.current, speakerDeviceId);
  }, [isHost, speakerDeviceId]);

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
      onAnnotation: applyIncomingAnnotation,
    });
    rtcRef.current = client;
    client.connect();
    return () => {
      client.disconnect();
      rtcRef.current = null;
    };
  }, [
    viewerRoomId,
    viewerParticipantId,
    viewerToken,
    streamViewerApprovedFile,
    applyIncomingAnnotation,
  ]);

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
    } else if (env.type === 'annotation') {
      const ev = env.payload as AnnotationEvent | undefined;
      if (ev?.kind) {
        applyIncomingAnnotation(ev);
      }
    }
  }, [isHost, hostSignal, activeRoomId, applyIncomingAnnotation]);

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

  // Cache the remote <video> bounding rect via ResizeObserver/scroll/resize so
  // 60Hz mouse_move pointer events avoid forcing synchronous browser layout reflow.
  const remoteRectRef = useRef<DOMRect | null>(null);
  const refreshRemoteRect = useCallback(() => {
    const el = remoteVideoRef.current ?? stageRef.current;
    remoteRectRef.current = el ? el.getBoundingClientRect() : null;
  }, []);

  useEffect(() => {
    if (isHost) return;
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
  }, [isHost, refreshRemoteRect]);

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
    ...(isHost ? [{ id: 'capture' as const, label: 'Capture', icon: Monitor }] : []),
    {
      id: 'meet',
      label: 'Meet',
      badge: meetPeers.length > 0 ? meetPeers.length : undefined,
      icon: Video,
    },
    ...(isHost
      ? [
          {
            id: 'people' as const,
            label: 'People',
            badge:
              pendingGuests.length > 0
                ? pendingGuests.length
                : approvedGuests.length > 0
                  ? approvedGuests.length
                  : undefined,
            icon: Users,
          },
        ]
      : []),
    {
      id: 'chat',
      label: 'Chat',
      badge: unreadChat > 0 ? unreadChat : undefined,
      icon: MessageSquare,
    },
    {
      id: 'files',
      label: 'Files',
      badge:
        isHost && incomingFileOffers.length > 0
          ? incomingFileOffers.length
          : unreadFiles > 0
            ? unreadFiles
            : undefined,
      icon: FolderSync,
    },
    {
      id: 'clipboard',
      label: 'Clipboard',
      badge: unreadClipboard > 0 ? unreadClipboard : undefined,
      icon: ClipboardCheck,
    },
  ];

  const defaultDrawerTab: Exclude<DrawerTab, null> = isHost ? 'capture' : 'chat';

  return (
    <div className="flex min-h-dvh flex-1 flex-col bg-canvas text-ink">
      {/* Slim 44px Studio Title Bar */}
      <header className="flex min-h-11 flex-wrap items-center justify-between gap-2 border-b border-line bg-rail px-3 py-1.5">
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
            {hostRoom?.title ?? 'Remote Session'}
          </span>
          <span className="hidden h-3.5 w-px bg-line-strong sm:inline-block" aria-hidden="true" />
          <span className="hidden items-center gap-1.5 font-mono text-[11px] text-ink-2 sm:inline-flex">
            <span
              className={`h-1.5 w-1.5 rounded-full ${
                isHost
                  ? shareState.active
                    ? 'bg-live'
                    : 'bg-ink-3'
                  : rtcSnap.connectionState === 'connected'
                    ? 'bg-live'
                    : 'bg-warn'
              }`}
            />
            {isHost
              ? `${shareState.active ? 'Sharing' : 'Paused'} · ${approvedGuests.length} viewer${approvedGuests.length === 1 ? '' : 's'}${hostHealth?.host_os ? ` · ${hostHealth.host_os}` : ''}`
              : rtcSnap.connectionState === 'connected'
                ? `${rttMs !== null ? `${rttMs}ms · ` : ''}${rtcSnap.relayed ? t('session.relay') : t('session.direct')}`
                : `${t('session.connecting')} (${rtcSnap.connectionState})`}
          </span>
        </div>

        <div className="flex flex-wrap items-center gap-1.5">
          {isHost && hostRoom ? (
            <>
              {/* Unified Copyable PIN + Invite Chip */}
              <button
                type="button"
                onClick={() => void handleCopy('link', shareUrl)}
                title="Copy session invite link"
                className="inline-flex h-7 items-center gap-1.5 whitespace-nowrap rounded-md border border-line-strong bg-canvas px-2.5 font-mono text-[11px] font-semibold tracking-wide text-ink transition hover:border-accent hover:bg-surface"
              >
                <span>{copiedKey === 'link' ? 'Copied Link' : formattedPin}</span>
                {copiedKey === 'link' ? (
                  <Check className="h-3 w-3 text-live-text" />
                ) : (
                  <Copy className="h-3 w-3 text-ink-3" />
                )}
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

              {anyControlGranted && (
                <button
                  type="button"
                  title="Revoke all remote control immediately (Ctrl+Alt+Shift+Backspace)"
                  onClick={() => void handlePanicCut()}
                  className="inline-flex h-7 items-center gap-1.5 rounded-md bg-danger px-2.5 text-[11.5px] font-semibold text-white transition hover:brightness-110"
                >
                  <OctagonAlert className="h-3.5 w-3.5" />
                  Stop Control
                </button>
              )}
            </>
          ) : (
            <>
              <span
                className={`inline-flex h-7 items-center gap-1.5 rounded-md border px-2.5 text-[11.5px] font-medium ${
                  rtcSnap.inputGranted
                    ? 'border-warn/40 bg-warn-soft text-warn-text'
                    : 'border-line-strong bg-surface text-ink-2'
                }`}
              >
                {rtcSnap.inputGranted ? (
                  <>
                    <MousePointer2 className="h-3 w-3" />
                    {t('session.controlOn')}
                  </>
                ) : (
                  <>
                    <ShieldCheck className="h-3 w-3 text-live-text" />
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

      {/* Viewer Remote-Control Modifier Strip (only when control is granted) */}
      {canControl && (
        <div className="flex flex-wrap items-center justify-between gap-2 border-b border-line bg-warn-soft/50 px-3.5 py-1.5 text-xs">
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="mr-0.5 text-[11px] font-medium text-warn-text">Keys</span>
            {STICKY_MODIFIERS.map((mod) => {
              const active = stickyMods.includes(mod.id);
              return (
                <button
                  key={mod.id}
                  type="button"
                  onClick={() => toggleStickyModifier(mod.id, mod.hid)}
                  className={`h-6 rounded border px-2 font-mono text-[11px] font-medium transition ${
                    active
                      ? 'border-accent bg-accent text-accent-ink'
                      : 'border-line-strong bg-surface text-ink-2 hover:text-ink'
                  }`}
                >
                  {mod.label}
                </button>
              );
            })}
            <span className="mx-0.5 h-3.5 w-px bg-line-strong" aria-hidden="true" />
            <button
              type="button"
              onClick={() => sendKeyCombo([41])}
              className="h-6 rounded border border-line-strong bg-surface px-2 font-mono text-[11px] text-ink-2 hover:text-ink"
            >
              Esc
            </button>
            <button
              type="button"
              onClick={() => sendKeyCombo([43])}
              className="h-6 rounded border border-line-strong bg-surface px-2 font-mono text-[11px] text-ink-2 hover:text-ink"
            >
              Tab
            </button>
            <button
              type="button"
              onClick={() => sendKeyCombo([224, 6])}
              className="h-6 rounded border border-line-strong bg-surface px-2 font-mono text-[11px] text-ink-2 hover:text-ink"
            >
              Ctrl+C
            </button>
            <button
              type="button"
              onClick={() => sendKeyCombo([224, 25])}
              className="h-6 rounded border border-line-strong bg-surface px-2 font-mono text-[11px] text-ink-2 hover:text-ink"
            >
              Ctrl+V
            </button>
            <button
              type="button"
              onClick={() => setTypeTextOpen((v) => !v)}
              className={`inline-flex h-6 items-center gap-1 rounded border px-2 text-[11px] font-medium transition ${
                typeTextOpen
                  ? 'border-accent-border bg-accent-soft text-accent-text'
                  : 'border-line-strong bg-surface text-ink-2 hover:text-ink'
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
            className="text-[11px] font-medium text-ink-2 hover:text-ink"
          >
            Release Keys
          </button>

          {typeTextOpen && (
            <form
              onSubmit={handleSendTypeText}
              className="mt-1 flex w-full items-center gap-2 border-t border-line pt-1.5"
            >
              <input
                type="text"
                value={typeTextDraft}
                onChange={(e) => setTypeTextDraft(e.target.value)}
                placeholder="Type text to inject directly on remote keyboard..."
                className="h-7 flex-1 rounded-md border border-line-strong bg-inset px-2.5 text-xs text-ink placeholder:text-ink-3 focus:border-accent focus:outline-none"
              />
              <button
                type="submit"
                className="h-7 rounded-md bg-accent px-3 text-xs font-medium text-accent-ink hover:bg-accent-hover"
              >
                Type
              </button>
            </form>
          )}
        </div>
      )}

      {/* Inline Knock / Approval Hairline Strips (Host only) */}
      {isHost && pendingGuests.length > 0 && (
        <div className="divide-y divide-line border-b border-line">
          {pendingGuests.map((guest) => (
            <div
              key={guest.id}
              className="flex flex-wrap items-center justify-between gap-3 bg-warn-soft/60 px-4 py-2 text-xs"
            >
              <div className="flex items-center gap-2">
                <span className="h-2 w-2 animate-pulse rounded-full bg-warn" />
                <span className="font-semibold text-ink">{guest.display_name}</span>
                <span className="text-ink-2">wants to join this session</span>
              </div>
              <div className="flex items-center gap-1.5">
                <button
                  type="button"
                  disabled={busyId === guest.id}
                  onClick={() => void handleApprove(guest.id, false)}
                  className="ta-control-shadow inline-flex h-7 items-center gap-1 rounded-md border border-line-strong bg-surface px-2.5 font-medium text-ink transition hover:bg-surface-hover"
                >
                  <UserCheck className="h-3.5 w-3.5 text-live-text" />
                  Allow View
                </button>
                <button
                  type="button"
                  disabled={busyId === guest.id}
                  onClick={() => void handleApprove(guest.id, true)}
                  className="ta-primary-shadow inline-flex h-7 items-center gap-1 rounded-md bg-accent px-2.5 font-medium text-accent-ink transition hover:bg-accent-hover"
                >
                  <MousePointer2 className="h-3.5 w-3.5" />
                  Allow Control
                </button>
                <button
                  type="button"
                  disabled={busyId === guest.id}
                  onClick={() => void handleRevoke(guest.id)}
                  className="inline-flex h-7 items-center gap-1 rounded-md px-2 text-danger-text transition hover:bg-danger-soft"
                >
                  <UserX className="h-3.5 w-3.5" />
                  Deny
                </button>
              </div>
            </div>
          ))}
        </div>
      )}

      {/* Inline Incoming File Offer Strip (Host only) */}
      {isHost && incomingFileOffers.length > 0 && (
        <div className="divide-y divide-line border-b border-line">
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

      {(notice || shareState.error || rtcSnap.error || rtcSnap.lastControlNotice) && (
        <div className="flex items-center justify-between gap-2 border-b border-line bg-surface px-4 py-1.5 text-xs text-ink-2">
          <span>{shareState.error ?? rtcSnap.error ?? notice ?? rtcSnap.lastControlNotice}</span>
          <button
            type="button"
            onClick={() => setNotice(null)}
            className="text-ink-3 hover:text-ink"
          >
            <X className="h-3.5 w-3.5" />
          </button>
        </div>
      )}

      {/* Full-Bleed Cinema Stage + Collapsible Right Inspector Rail */}
      <div className="flex min-h-0 flex-1 flex-col lg:flex-row">
        {isHost ? (
          <section
            ref={stageRef}
            aria-label="Host screen preview and file drop zone"
            onDragOver={handleStageDragOver}
            onDragLeave={handleStageDragLeave}
            onDrop={handleStageDrop}
            className={`relative flex min-h-[60vh] flex-1 select-none items-center justify-center overflow-hidden bg-stage pb-16 transition ${
              dragOver ? 'ring-2 ring-inset ring-accent' : ''
            }`}
          >
            <video
              ref={hostVideoRef}
              autoPlay
              muted
              playsInline
              className={`h-full max-h-[82vh] w-full object-contain transition-opacity ${
                stageView !== 'screen'
                  ? 'hidden'
                  : hostPreviewStream
                    ? 'opacity-100'
                    : 'pointer-events-none opacity-0'
              }`}
            />
            {stageView === 'screen' ? (
              <>
                <AnnotationCanvas
                  stageRef={stageRef}
                  videoRef={hostVideoRef}
                  fitMode="fit"
                  store={annotationStoreRef.current}
                  revision={annotationRevision}
                  tool={annotationTool}
                  color={annotationColor}
                  selfActorId="p_host"
                  selfActorName={`${hostRoom?.host_name ?? 'Host'} (Host)`}
                  onEmit={handleEmitAnnotation}
                />
                {!hostPreviewStream && (
                  <div className="absolute inset-0 flex flex-col items-center justify-center p-6 text-center">
                    <div className="flex h-12 w-12 items-center justify-center rounded-lg border border-white/10 bg-white/5 text-[#B8C8FF]">
                      <MonitorUp className="h-5 w-5" />
                    </div>
                    <h2 className="mt-4 text-[15px] font-semibold tracking-tight text-white">
                      Choose a screen or window to share
                    </h2>
                    <p className="mt-1 max-w-sm text-xs leading-relaxed text-[#9EA6B4]">
                      Uses your OS native screen picker (Wayland, macOS, or Windows). Drop files
                      anywhere on this stage to share with viewers.
                    </p>
                    <button
                      type="button"
                      onClick={() => void startHostScreenShare()}
                      className="ta-primary-shadow mt-5 inline-flex h-9 items-center gap-2 rounded-md bg-accent px-4 text-xs font-medium text-accent-ink transition hover:bg-accent-hover"
                    >
                      <MonitorUp className="h-4 w-4" />
                      Share Screen
                    </button>
                  </div>
                )}
              </>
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
            {dragOver && (
              <div className="pointer-events-none absolute inset-0 flex items-center justify-center bg-black/75 backdrop-blur-xs">
                <div className="flex flex-col items-center gap-2 rounded-lg border border-dashed border-accent bg-accent-soft px-8 py-6 text-center">
                  <FileUp className="h-7 w-7 text-[#B8C8FF]" />
                  <p className="text-sm font-semibold text-white">Drop file to share with room</p>
                  <p className="font-mono text-[11px] text-[#B4BCCB]">
                    Resumable HTTPS · SHA-256 verified
                  </p>
                </div>
              </div>
            )}

            {/* Floating Bottom Studio Dock (Host) */}
            <div
              role="toolbar"
              aria-label="Session controls"
              className="ta-dock-shadow absolute bottom-3.5 left-1/2 z-20 flex -translate-x-1/2 items-center gap-1 rounded-[10px] border border-line-strong bg-dock p-1 backdrop-blur-md"
            >
              <button
                type="button"
                onClick={() =>
                  shareState.active ? stopHostScreenShare() : void startHostScreenShare()
                }
                className={`inline-flex h-8 items-center gap-1.5 rounded-md px-3 text-xs font-medium transition ${
                  shareState.active
                    ? 'bg-accent-soft text-accent-text hover:bg-surface-hover'
                    : 'ta-primary-shadow bg-accent text-accent-ink hover:bg-accent-hover'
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
                    Share
                  </>
                )}
              </button>

              <span className="mx-0.5 h-4 w-px bg-line-strong" aria-hidden="true" />

              <button
                type="button"
                aria-label={meetLocal.micOn ? 'Mute microphone' : 'Unmute microphone'}
                title={meetLocal.micOn ? 'Mute Meet mic' : 'Join Meet voice'}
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
                aria-label={t('annotate.laser')}
                title={t('annotate.laser')}
                onClick={() => setAnnotationTool((cur) => (cur === 'laser' ? 'off' : 'laser'))}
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
                onClick={() => setAnnotationTool((cur) => (cur === 'pen' ? 'off' : 'pen'))}
                className={`inline-flex h-8 w-8 items-center justify-center rounded-md transition ${
                  annotationTool === 'pen'
                    ? 'bg-accent-soft text-accent-text'
                    : 'text-ink-2 hover:bg-surface-hover hover:text-ink'
                }`}
              >
                <PenTool className="h-3.5 w-3.5" />
              </button>

              {(annotationTool !== 'off' || annotationStoreRef.current.hasContent()) && (
                <>
                  <button
                    type="button"
                    aria-label="Cycle annotation color"
                    title="Cycle annotation color"
                    onClick={() =>
                      setAnnotationColorIdx((i) => (i + 1) % ANNOTATION_PALETTE.length)
                    }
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

              <span className="mx-0.5 h-4 w-px bg-line-strong" aria-hidden="true" />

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

              {isSessionRecordingSupported() && (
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

              <button
                type="button"
                aria-label={t('shot.capture')}
                title={t('shot.capture')}
                onClick={() => void handleTakeScreenshot()}
                className="inline-flex h-8 w-8 items-center justify-center rounded-md text-ink-2 transition hover:bg-surface-hover hover:text-ink"
              >
                <Camera className="h-3.5 w-3.5" />
              </button>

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

              <button
                type="button"
                onClick={() => void handleEndSession()}
                className="inline-flex h-8 items-center justify-center rounded-md bg-danger px-3 text-xs font-semibold text-white transition hover:brightness-110"
              >
                End
              </button>
            </div>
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
            className={`relative flex min-h-[60vh] flex-1 select-none items-center justify-center overflow-hidden bg-stage pb-16 transition ${
              dragOver
                ? 'ring-2 ring-inset ring-accent'
                : canControl
                  ? 'cursor-crosshair ring-1 ring-inset ring-warn/60'
                  : ''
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
              className={`h-full max-h-[82vh] w-full transition-opacity ${
                fitMode === 'fit' ? 'object-contain' : 'object-none'
              } ${stageView !== 'screen' ? 'hidden' : remoteVideoReady ? 'opacity-100' : 'opacity-0'}`}
            />
            {stageView === 'screen' ? (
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
                  selfActorId={viewerParticipantId || 'viewer'}
                  selfActorName={viewerSession?.displayName || 'Viewer'}
                  onEmit={handleEmitAnnotation}
                />
                {!remoteVideoReady && (
                  <div className="pointer-events-none absolute inset-0 flex flex-col items-center justify-center p-6 text-center">
                    <div className="h-8 w-8 animate-spin rounded-full border-2 border-white/15 border-t-accent" />
                    <p className="mt-4 text-sm font-medium text-white">
                      {rtcSnap.connectionState === 'connected'
                        ? t('session.waitingForHost')
                        : t('session.connecting')}
                    </p>
                    <p className="mt-1 text-xs text-[#8F98A8]">
                      {t('session.videoStartsAutomatically')} {t('session.dropFilesHint')}
                    </p>
                  </div>
                )}
              </>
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
            {dragOver && (
              <div className="pointer-events-none absolute inset-0 flex items-center justify-center bg-black/75 backdrop-blur-xs">
                <div className="flex flex-col items-center gap-2 rounded-lg border border-dashed border-accent bg-accent-soft px-8 py-6 text-center">
                  <FileUp className="h-7 w-7 text-[#B8C8FF]" />
                  <p className="text-sm font-semibold text-white">Drop file to send to host</p>
                  <p className="font-mono text-[11px] text-[#B4BCCB]">
                    Host approves · SHA-256 verified
                  </p>
                </div>
              </div>
            )}

            {/* Floating Bottom Studio Dock (Viewer — hidden on coarse-pointer touch screens) */}
            <div
              data-touch-ui="true"
              role="toolbar"
              aria-label="Viewer session controls"
              onPointerDown={(e) => e.stopPropagation()}
              onPointerMove={(e) => e.stopPropagation()}
              onPointerUp={(e) => e.stopPropagation()}
              className="ta-dock-shadow absolute bottom-3.5 left-1/2 z-20 flex -translate-x-1/2 items-center gap-1 rounded-[10px] border border-line-strong bg-dock p-1 backdrop-blur-md [@media(pointer:coarse)]:hidden"
            >
              <button
                type="button"
                aria-label={meetLocal.micOn ? 'Mute microphone' : 'Unmute microphone'}
                title={meetLocal.micOn ? 'Mute Meet mic' : 'Join Meet voice'}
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

              <span className="mx-0.5 h-4 w-px bg-line-strong" aria-hidden="true" />

              <button
                type="button"
                aria-label={audioMuted ? 'Unmute remote audio' : 'Mute remote audio'}
                title={audioMuted ? 'Unmute remote desktop audio' : 'Mute remote desktop audio'}
                onClick={() => setAudioMuted((m) => !m)}
                className={`inline-flex h-8 w-8 items-center justify-center rounded-md transition ${
                  audioMuted
                    ? 'text-ink-2 hover:bg-surface-hover hover:text-ink'
                    : 'bg-accent-soft text-accent-text'
                }`}
              >
                {audioMuted ? <VolumeX className="h-4 w-4" /> : <Volume2 className="h-4 w-4" />}
              </button>

              <button
                type="button"
                aria-label={t('annotate.laser')}
                title={t('annotate.laser')}
                onClick={() => setAnnotationTool((cur) => (cur === 'laser' ? 'off' : 'laser'))}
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
                onClick={() => setAnnotationTool((cur) => (cur === 'pen' ? 'off' : 'pen'))}
                className={`inline-flex h-8 w-8 items-center justify-center rounded-md transition ${
                  annotationTool === 'pen'
                    ? 'bg-accent-soft text-accent-text'
                    : 'text-ink-2 hover:bg-surface-hover hover:text-ink'
                }`}
              >
                <PenTool className="h-3.5 w-3.5" />
              </button>

              {(annotationTool !== 'off' || annotationStoreRef.current.hasContent()) && (
                <>
                  <button
                    type="button"
                    aria-label="Cycle annotation color"
                    title="Cycle annotation color"
                    onClick={() =>
                      setAnnotationColorIdx((i) => (i + 1) % ANNOTATION_PALETTE.length)
                    }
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

              <span className="mx-0.5 h-4 w-px bg-line-strong" aria-hidden="true" />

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

              {isSessionRecordingSupported() && (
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

              <button
                type="button"
                aria-label={t('shot.capture')}
                title={t('shot.capture')}
                onClick={() => void handleTakeScreenshot()}
                className="inline-flex h-8 w-8 items-center justify-center rounded-md text-ink-2 transition hover:bg-surface-hover hover:text-ink"
              >
                <Camera className="h-3.5 w-3.5" />
              </button>

              <select
                aria-label={t('quality.label')}
                title={t('quality.label')}
                value={rtcSnap.qualityOverride || 'auto'}
                onChange={(e) => handleQualityOverrideChange(e.target.value)}
                className="h-7 rounded border border-line-strong bg-surface px-1.5 text-[11px] font-medium text-ink-2 focus:border-accent focus:outline-none"
              >
                <option value="auto">{t('quality.auto')}</option>
                <option value="high">{t('quality.high')}</option>
                <option value="balanced">{t('quality.balanced')}</option>
                <option value="low">{t('quality.low')}</option>
                <option value="clarity">{t('quality.clarity')}</option>
              </select>

              <button
                type="button"
                aria-label="Toggle fullscreen"
                title={t('session.fullscreen')}
                onClick={() => void handleFullscreen()}
                className="inline-flex h-8 w-8 items-center justify-center rounded-md text-ink-2 transition hover:bg-surface-hover hover:text-ink"
              >
                <Maximize2 className="h-3.5 w-3.5" />
              </button>

              {onLeaveViewer && (
                <>
                  <span className="mx-0.5 h-4 w-px bg-line-strong" aria-hidden="true" />
                  <button
                    type="button"
                    onClick={onLeaveViewer}
                    className="inline-flex h-8 items-center justify-center rounded-md bg-danger px-3 text-xs font-semibold text-white transition hover:brightness-110"
                  >
                    {t('session.leave')}
                  </button>
                </>
              )}
            </div>
          </div>
        )}

        {/* Collapsible Hairline Right Inspector Rail */}
        {drawer && (
          <aside className="flex max-h-[82vh] w-full shrink-0 flex-col border-t border-line bg-rail lg:max-h-none lg:w-[308px] lg:border-t-0 lg:border-l">
            {/* Segmented Inspector Icon Bar */}
            <div
              role="tablist"
              aria-label="Session inspector"
              className="grid gap-1 border-b border-line p-1.5"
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
                      if (tab.id === 'chat') setUnreadChat(0);
                      if (tab.id === 'files') setUnreadFiles(0);
                      if (tab.id === 'clipboard') setUnreadClipboard(0);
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

            {drawer === 'people' && isHost && (
              <div className="flex-1 space-y-4 overflow-y-auto p-3.5">
                <div className="flex items-center justify-between">
                  <h3 className="text-xs font-semibold text-ink">Participants</h3>
                  <span className="font-mono text-[11px] text-ink-3">
                    {approvedGuests.length} connected
                  </span>
                </div>

                {/* Remote Control Engine Status Row */}
                <div className="border-y border-line py-2.5 text-[11.5px]">
                  <div className="flex items-center justify-between">
                    <span className="font-medium text-ink">Remote Input Engine</span>
                    <span
                      className={`inline-flex items-center gap-1.5 font-mono text-[10.5px] ${
                        inputReady ? 'text-live-text' : 'text-warn-text'
                      }`}
                    >
                      <span
                        className={`h-1.5 w-1.5 rounded-full ${inputReady ? 'bg-live' : 'bg-warn'}`}
                      />
                      {inputReady ? 'Ready' : 'Setup Needed'}
                    </span>
                  </div>
                  <p className="mt-1 font-mono text-[10.5px] text-ink-3">
                    {hostHealth?.host_os ?? 'host'} · {inputBackend || 'native'}
                    {roomStats?.injected_events ? ` · ${roomStats.injected_events} events` : ''}
                  </p>
                  {!inputReady && inputHint && <p className="mt-1 text-warn-text">{inputHint}</p>}
                  {roomStats?.last_input_error && (
                    <p className="mt-1 text-danger-text">
                      Last error: {roomStats.last_input_error}
                    </p>
                  )}
                </div>

                {approvedGuests.length === 0 ? (
                  <p className="text-xs text-ink-3">
                    Copy the PIN invite link or QR code above to bring viewers in.
                  </p>
                ) : (
                  <div className="divide-y divide-line">
                    {approvedGuests.map((p) => (
                      <div key={p.id} className="space-y-2 py-2.5 text-xs">
                        <div className="flex items-center justify-between">
                          <span className="font-medium text-ink">{p.display_name}</span>
                          <span className="inline-flex items-center gap-1.5 text-[11px] text-ink-2">
                            <span
                              className={`h-1.5 w-1.5 rounded-full ${
                                p.input_granted ? 'bg-warn' : 'bg-live'
                              }`}
                            />
                            {p.input_granted ? 'Control' : 'View'}
                          </span>
                        </div>
                        <div className="flex items-center gap-1.5">
                          <button
                            type="button"
                            disabled={busyId === p.id}
                            onClick={() => void handleToggleControl(p.id, !p.input_granted)}
                            className={`h-7 flex-1 rounded-md border px-2 text-[11.5px] font-medium transition ${
                              p.input_granted
                                ? 'border-warn/40 bg-warn-soft text-warn-text'
                                : 'ta-control-shadow border-line-strong bg-surface text-ink hover:bg-surface-hover'
                            }`}
                          >
                            {p.input_granted ? 'Demote to View' : 'Grant Control'}
                          </button>
                          <button
                            type="button"
                            onClick={() => void handleRevoke(p.id)}
                            className="h-7 rounded-md px-2 text-[11.5px] text-danger-text transition hover:bg-danger-soft"
                          >
                            Kick
                          </button>
                        </div>
                      </div>
                    ))}
                  </div>
                )}
              </div>
            )}

            {drawer === 'chat' && (
              <>
                <div className="flex items-center justify-between border-b border-line px-3.5 py-2.5">
                  <h3 className="text-xs font-semibold text-ink">Session Chat</h3>
                  <span className="font-mono text-[10.5px] text-ink-3">E2EE</span>
                </div>
                <div className="flex-1 space-y-3 overflow-y-auto px-3.5 py-3">
                  {messages.length === 0 ? (
                    <p className="text-xs text-ink-3">No messages yet.</p>
                  ) : (
                    messages.map((m) => {
                      const isSelf = isHost
                        ? m.sender_id === 'p_host'
                        : m.sender_id === viewerParticipantId;
                      return (
                        <div key={m.message_id} className="space-y-0.5 text-xs">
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
                    })
                  )}
                  <div ref={chatEndRef} />
                </div>
                <form
                  onSubmit={(e) => void handleSendChat(e)}
                  className="flex gap-1.5 border-t border-line p-2.5"
                >
                  <input
                    type="text"
                    value={chatDraft}
                    onChange={(e) => setChatDraft(e.target.value)}
                    placeholder="Message session..."
                    className="h-8 flex-1 rounded-md border border-line-strong bg-inset px-2.5 text-xs text-ink placeholder:text-ink-3 focus:border-accent focus:outline-none"
                  />
                  <button
                    type="submit"
                    disabled={chatSending || !chatDraft.trim()}
                    aria-label="Send message"
                    className="ta-primary-shadow inline-flex h-8 w-8 items-center justify-center rounded-md bg-accent text-accent-ink transition hover:bg-accent-hover disabled:opacity-45"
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
                className="flex-1 space-y-3 overflow-y-auto p-3.5"
              >
                <div className="flex items-center justify-between">
                  <h3 className="text-xs font-semibold text-ink">Files</h3>
                  <span className="font-mono text-[10.5px] text-ink-3">SHA-256</span>
                </div>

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
                  className="flex w-full flex-col items-center justify-center gap-1 rounded-md border border-dashed border-line-strong bg-inset py-3.5 text-xs font-medium text-ink transition hover:border-accent hover:bg-surface disabled:opacity-50"
                >
                  <span className="inline-flex items-center gap-1.5">
                    <FileUp className="h-3.5 w-3.5 text-accent-text" />
                    {uploadingName ? `Uploading ${uploadingName}...` : 'Choose or Drop Files'}
                  </span>
                  <span className="text-[10.5px] text-ink-3">
                    Resumable · SHA-256 integrity verified
                  </span>
                </button>

                {transfers.length === 0 ? (
                  <p className="pt-2 text-center text-xs text-ink-3">
                    No shared files in this session.
                  </p>
                ) : (
                  <div className="divide-y divide-line border-t border-line">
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
                        <div key={tr.id} className="space-y-1.5 py-2.5 text-xs">
                          <div className="flex items-start justify-between gap-2">
                            <div className="min-w-0">
                              <p className="truncate font-mono text-[11.5px] font-medium text-ink">
                                {tr.safe_file_name}
                              </p>
                              <p className="text-[11px] text-ink-3">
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
                                  className="ta-control-shadow inline-flex h-6 items-center gap-1 rounded border border-line-strong bg-surface px-2 text-[11px] font-medium text-ink hover:bg-surface-hover"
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
                            <div className="flex items-center gap-1.5 pt-1">
                              <button
                                type="button"
                                onClick={() => void handleHostTransferDecision(tr.id, true)}
                                className="ta-primary-shadow h-6 flex-1 rounded bg-accent text-[11px] font-medium text-accent-ink hover:bg-accent-hover"
                              >
                                Accept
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
                    })}
                  </div>
                )}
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
                      ? `${hostRoom?.host_name ?? 'Host'} (Host)`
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

            {drawer === 'clipboard' && (
              <div className="flex flex-1 flex-col gap-3 overflow-y-auto p-3.5">
                <div className="flex items-center justify-between">
                  <h3 className="text-xs font-semibold text-ink">Clipboard Sync</h3>
                  <span className="font-mono text-[10.5px] text-ink-3">Two-way</span>
                </div>

                <button
                  type="button"
                  onClick={() => void handleGrabAndSyncClipboard()}
                  className="ta-control-shadow inline-flex h-8 w-full items-center justify-center gap-1.5 rounded-md border border-line-strong bg-surface text-xs font-medium text-ink transition hover:bg-surface-hover"
                >
                  <ClipboardPaste className="h-3.5 w-3.5 text-accent-text" />
                  Send My Clipboard Now
                </button>

                <form onSubmit={(e) => void handleSyncClipboard(e)} className="space-y-2">
                  <textarea
                    rows={3}
                    value={clipboardText}
                    onChange={(e) => setClipboardText(e.target.value)}
                    placeholder="Or paste text here to sync..."
                    className="w-full rounded-md border border-line-strong bg-inset p-2.5 text-xs text-ink placeholder:text-ink-3 focus:border-accent focus:outline-none"
                  />
                  <label className="flex cursor-pointer items-center gap-2 text-[11px] text-ink-2">
                    <input
                      type="checkbox"
                      checked={clipboardSensitive}
                      onChange={(e) => setClipboardSensitive(e.target.checked)}
                      className="h-3.5 w-3.5 rounded border-line-strong bg-inset accent-accent"
                    />
                    Mark as sensitive (host drops it, never synced)
                  </label>
                  <button
                    type="submit"
                    disabled={!clipboardText.trim()}
                    className="ta-primary-shadow h-8 w-full rounded-md bg-accent text-xs font-medium text-accent-ink transition hover:bg-accent-hover disabled:opacity-45"
                  >
                    Sync Clipboard
                  </button>
                  {clipboardMsg && <p className="text-[11px] text-ink-2">{clipboardMsg}</p>}
                </form>

                {clipboardFeed.length > 0 && (
                  <div className="space-y-1 border-t border-line pt-3">
                    <p className="pb-1 text-[11px] font-medium text-ink-3">Recent Clips</p>
                    <div className="divide-y divide-line">
                      {clipboardFeed.slice(0, 8).map((ev) => {
                        const decoded = decodeUTF8Base64(ev.content_base64);
                        return (
                          <div
                            key={ev.event_id}
                            className="flex items-start justify-between gap-2 py-2 text-xs"
                          >
                            <p className="line-clamp-3 flex-1 break-all text-ink-2">{decoded}</p>
                            <button
                              type="button"
                              onClick={() => void handleCopy(ev.event_id, decoded)}
                              className="shrink-0 rounded p-1 text-ink-3 transition hover:bg-surface hover:text-ink"
                              aria-label="Copy synced text"
                            >
                              {copiedKey === ev.event_id ? (
                                <Check className="h-3.5 w-3.5 text-live-text" />
                              ) : (
                                <Copy className="h-3.5 w-3.5" />
                              )}
                            </button>
                          </div>
                        );
                      })}
                    </div>
                  </div>
                )}
              </div>
            )}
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

            <div className="flex items-center justify-between border-y border-line py-2 text-xs">
              <span className="text-ink-2">Session PIN</span>
              <span className="font-mono text-base font-semibold tracking-widest text-ink">
                {formattedPin}
              </span>
            </div>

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
    </div>
  );
}
