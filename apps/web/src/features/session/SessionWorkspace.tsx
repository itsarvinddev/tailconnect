import type {
  AnnotationEvent,
  ChatMessage,
  CursorShapeEvent,
  InputEvent,
  MeetParticipant,
  RemoteCursorEvent,
  RoomShareControlState,
  RoomStatsResponse,
  TransferRecord,
} from '@tailassist/protocol';
import { MessageSquare, Monitor, Users, Video } from 'lucide-react';
import { type DragEvent, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { NativeCapturePanel } from '../../components/capture/NativeCapturePanel';
import { StatsHud } from '../../components/hud/StatsHud';
import { MeetStageGrid } from '../../components/meet/MeetStageGrid';
import { MeetAudioRenderer, MeetStatusPanel } from '../../components/meet/MeetStatusPanel';
import { AnnotationCanvas } from '../../components/session/AnnotationCanvas';
import { ShortcutSheetDialog } from '../../components/session/ShortcutSheetDialog';
import { hostPlatformFromOS } from '../../components/touch/keyLabels';
import { RemoteTouchLayer } from '../../components/touch/RemoteTouchLayer';
import { defaultActorColor } from '../../lib/annotations';
import { api, type PrivacyScreenStatus } from '../../lib/api';
import { applyAudioSinkId, loadPreferredDevices } from '../../lib/audio/devices';
import {
  isNoiseSuppressionSupported,
  loadIncomingDenoiseEnabled,
  loadNoiseSuppressionMode,
  type NoiseSuppressionMode,
  saveIncomingDenoiseEnabled,
} from '../../lib/audio/noiseSuppression';
import { loadPttEnabled, savePttEnabled } from '../../lib/audio/ptt';
import { type DisplayMode, displayManager, viewerMatchMode } from '../../lib/displayManager';
import { useI18n } from '../../lib/i18n';
import { resolveParticipantLabel } from '../../lib/meet';
import type { MeetStageParticipant, StageViewMode } from '../../lib/meetLayout';
import {
  clearParticipantSession,
  clearRoomParticipantSessions,
} from '../../lib/participantSession';
import {
  HOST_MEET_PEER_ID,
  INITIAL_MEET_LOCAL,
  type MeetLocalState,
  type MeetPeerStream,
  TailAssistWebRTC,
  type WebRTCSessionSnapshot,
} from '../../lib/webrtc';
import type { ClipboardOffer } from './clipboardOffer';
import { ChatSidebar } from './components/ChatSidebar';
import { ClipboardDownloadPill } from './components/ClipboardDownloadPill';
import { DisplayMatchNotice, displayMatchMessage } from './components/DisplayMatchNotice';
import { FloatingControlDock } from './components/FloatingControlDock';
import { PeopleControlPanel } from './components/PeopleControlPanel';
import { QrInviteDialog } from './components/QrInviteDialog';
import { RoomClosedDialog } from './components/RoomClosedDialog';
import { SessionBanners } from './components/SessionBanners';
import { type InspectorTabDef, SessionHeader } from './components/SessionHeader';
import { StageDragOverlay } from './components/StageDragOverlay';
import {
  EmptyScreenStage,
  LocalShareStageOverlay,
  RemoteScreenIndicators,
} from './components/StageStatusOverlays';
import { useAnnotations } from './hooks/useAnnotations';
import { useChatComposer } from './hooks/useChatComposer';
import { useClipboardOffer } from './hooks/useClipboardOffer';
import { useClipboardSync } from './hooks/useClipboardSync';
import { useFileTransfers } from './hooks/useFileTransfers';
import { useRemoteInput } from './hooks/useRemoteInput';
import { useScreenShare } from './hooks/useScreenShare';
import { useSessionRecording } from './hooks/useSessionRecording';
import { useSessionShortcuts } from './hooks/useSessionShortcuts';
import { useStageFullscreen } from './hooks/useStageFullscreen';
import { useViewerHostLock } from './hooks/useViewerHostLock';
import { useWindowDrop } from './hooks/useWindowDrop';
import {
  buildUnifiedFeed,
  type ControlRequest,
  type DrawerTab,
  formatPinCode,
  ICE_UDP_HINT_DELAY_MS,
  INITIAL_RTC,
  isViewerWebRTCStalledState,
  type RoomClosedState,
  resolveActiveCodecLabel,
  type SessionWorkspaceProps,
  shouldClearDragOver,
  upsertTransfer,
} from './sessionHelpers';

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
  // Primitive viewer identifiers so parent re-renders NEVER tear down WebRTC.
  const viewerRoomId = viewerSession?.roomId ?? '';
  const viewerParticipantId = viewerSession?.participantId ?? '';
  const viewerToken = viewerSession?.token ?? '';
  const myActorId = isHost ? 'p_host' : viewerParticipantId;

  // Subscribes the whole session subtree to locale changes.
  const { t } = useI18n();

  const [drawer, setDrawer] = useState<DrawerTab>(() => (isDirectRemote ? null : 'activity'));
  const drawerRef = useRef<DrawerTab>(drawer);
  drawerRef.current = drawer;

  const [unreadActivity, setUnreadActivity] = useState(0);
  const [togglingPin, setTogglingPin] = useState(false);
  const [enablingFunnel, setEnablingFunnel] = useState(false);
  const [inAppHudHidden, setInAppHudHidden] = useState(false);
  const [inAppHudSec, setInAppHudSec] = useState(0);
  const [remoteCursorShape, setRemoteCursorShape] = useState<CursorShapeEvent | null>(null);
  const [roomClosedState, setRoomClosedState] = useState<RoomClosedState | null>(null);
  const [controlRequests, setControlRequests] = useState<ControlRequest[]>([]);
  const [controlReqSent, setControlReqSent] = useState(false);
  const [copiedKey, setCopiedKey] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [busyId, setBusyId] = useState<string | null>(null);
  const [qrOpen, setQrOpen] = useState(false);
  const [privacyStatus, setPrivacyStatus] = useState<PrivacyScreenStatus | null>(null);
  const [privacyBusy, setPrivacyBusy] = useState(false);
  const [iceUdpHintVisible, setIceUdpHintVisible] = useState(false);

  const [roomStats, setRoomStats] = useState<RoomStatsResponse | null>(null);
  const hostVideoRef = useRef<HTMLVideoElement | null>(null);

  // Unified bidirectional room state (single source of truth for Meet + Screen Share + Remote Control)
  const [roomState, setRoomState] = useState<RoomShareControlState | null>(null);
  const [hostMeetSnap, setHostMeetSnap] = useState<WebRTCSessionSnapshot>(INITIAL_RTC);
  const [hostRemoteStream, setHostRemoteStream] = useState<MediaStream | null>(null);
  const [peerScreenStreams, setPeerScreenStreams] = useState<Record<string, MediaStream>>({});

  const localInputWsRef = useRef<WebSocket | null>(null);
  const isPeerSharingLocalRef = useRef(false);
  const myGrantedControllersRef = useRef<string[]>([]);
  const roomMembersRef = useRef<MeetParticipant[]>([]);

  // Viewer WebRTC + remote control ergonomics state
  const [rtcSnap, setRtcSnap] = useState<WebRTCSessionSnapshot>(INITIAL_RTC);
  const [remoteVideoReady, setRemoteVideoReady] = useState(false);
  const [audioMuted, setAudioMuted] = useState(true);
  const [fitMode, setFitMode] = useState<'fit' | 'native'>('fit');
  const [hudVisible, setHudVisible] = useState(false);
  const rtcRef = useRef<TailAssistWebRTC | null>(null);
  const remoteVideoRef = useRef<HTMLVideoElement | null>(null);
  const stageRef = useRef<HTMLDivElement | null>(null);

  // Shared session tools: Meet Voice/Video, Chat, Files (clipboard auto-syncs silently on remote control)
  const [meetLocal, setMeetLocal] = useState<MeetLocalState>(INITIAL_MEET_LOCAL);
  const [meetPeers, setMeetPeers] = useState<MeetPeerStream[]>([]);
  const hostMeetRef = useRef<TailAssistWebRTC | null>(null);
  const [messages, setMessages] = useState<ChatMessage[]>([]);

  const openDrawer = useCallback((tab: DrawerTab) => {
    setDrawer((curr) => {
      const next = curr === tab ? null : tab;
      if (next === 'activity') setUnreadActivity(0);
      return next;
    });
  }, []);

  const openActivityDrawer = useCallback(() => {
    setDrawer('activity');
    setUnreadActivity(0);
  }, []);

  const {
    transfers,
    setTransfers,
    uploadingName,
    dragOver,
    downloadingTransferIds,
    transferDestinations,
    dropDestination,
    setDropDestination,
    incomingFileOffers,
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
  } = useFileTransfers({
    isHost,
    activeRoomId,
    hostRoom,
    viewerRoomId,
    viewerParticipantId,
    viewerToken,
    rtcRef,
    setNotice,
    onOpenActivityDrawer: openActivityDrawer,
  });
  const { clipboardOffer, offerTransfer, dismissOffer } = useClipboardOffer();
  const downloadClipboardOffer = useCallback(
    (offer: ClipboardOffer) => {
      dismissOffer();
      // One click can open one save dialog, and four downloads run at a time.
      // Past either limit the files are listed for the user to pick from.
      const savePicker = 'showSaveFilePicker' in window;
      if (offer.transfers.length > (savePicker ? 1 : 4)) {
        openActivityDrawer();
        return;
      }
      for (const tr of offer.transfers) void handleDownloadRoomTransfer(tr);
    },
    [dismissOffer, handleDownloadRoomTransfer, openActivityDrawer],
  );

  const {
    chatDraft,
    setChatDraft,
    pendingAttachments,
    chatSending,
    fileInputRef,
    chatInputRef,
    chatEndRef,
    addPendingFiles,
    removePendingAttachment,
    handleChatPaste,
    resizeChatInput,
    keepConvertedPasteAsInlineText,
    handleSendChat,
  } = useChatComposer({
    isHost,
    activeRoomId,
    hostRoom,
    viewerRoomId,
    viewerParticipantId,
    viewerToken,
    setMessages,
    setNotice,
    onUploadFiles: handleFileUpload,
  });

  // Auto-scroll unified Chat & Files feed to newest item whenever drawer is open or items arrive.
  const unifiedFeed = useMemo(() => buildUnifiedFeed(messages, transfers), [messages, transfers]);

  useEffect(() => {
    if (drawer === 'activity' && unifiedFeed.length > 0) {
      chatEndRef.current?.scrollIntoView({ behavior: 'smooth', block: 'end' });
    }
  }, [drawer, unifiedFeed.length, chatEndRef]);

  const inputReady = roomStats?.input_ready ?? hostHealth?.input_ready ?? true;

  const {
    nativeCapture,
    setNativeCapture,
    shareState,
    localDaemonStatus,
    peerBrowserShareState,
    isHostSharingLocal,
    isPeerSharingLocal,
    isSharingScreen,
    localSharePreviewStream,
    shareStarting,
    stopHostScreenShare,
    stopPeerScreenShare,
    handleStartMyScreenShare,
    handleStopMyScreenShare,
  } = useScreenShare({
    isHost,
    hostRoom,
    viewerRoomId,
    viewerParticipantId,
    viewerToken,
    inputReady,
    autoStartShare,
    onAutoShareHandled,
    hostMeetRef,
    rtcRef,
    hostVideoRef,
    localInputWsRef,
    isPeerSharingLocalRef,
    setNotice,
    setControlRequests,
  });

  // Sync audioMuted toggle onto the remote screen <video> element.
  useEffect(() => {
    const el = remoteVideoRef.current;
    if (!el) return;
    el.muted = audioMuted;
    if (!audioMuted && el.paused) {
      void el.play().catch(() => {});
    }
  }, [audioMuted]);

  const {
    annotationStoreRef,
    remoteCursorsRef,
    canvasRedrawRef,
    annotationRevision,
    annotationTool,
    setAnnotationTool,
    annotationColor,
    dualCursorActive,
    applyIncomingAnnotation,
    handleEmitAnnotation,
    handleIncomingRemoteCursor,
    handleUndoAnnotation,
    handleClearAnnotations,
    cycleAnnotationColor,
  } = useAnnotations({
    isHost,
    activeRoomId,
    myActorId,
    viewerParticipantId,
    viewerDisplayName: viewerSession?.displayName,
    hostMeetRef,
    rtcRef,
    isPeerSharingLocalRef,
  });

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
        clearRoomParticipantSessions(hostRoomId);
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

  // Surface actionable UDP firewall / Tailscale ACL Grants diagnostic hint if viewer
  // WebRTC stays in connecting/checking or failed/disconnected for > 6s without connecting.
  const viewerRtcStalled =
    !isHost &&
    Boolean(viewerRoomId) &&
    isViewerWebRTCStalledState(rtcSnap.connectionState, rtcSnap.iceState);

  useEffect(() => {
    if (!viewerRoomId || !viewerRtcStalled) {
      setIceUdpHintVisible(false);
      return;
    }
    const timer = window.setTimeout(() => {
      setIceUdpHintVisible(true);
    }, ICE_UDP_HINT_DELAY_MS);
    return () => window.clearTimeout(timer);
  }, [viewerRtcStalled, viewerRoomId]);

  const privacyAuth = useMemo(
    () =>
      !isHost && viewerRoomId && viewerParticipantId && viewerToken
        ? { roomId: viewerRoomId, participantId: viewerParticipantId, token: viewerToken }
        : undefined,
    [isHost, viewerRoomId, viewerParticipantId, viewerToken],
  );
  const canUsePrivacyScreen = isHost || canControl;

  useEffect(() => {
    if (!activeRoomId || !canUsePrivacyScreen) {
      setPrivacyStatus(null);
      return;
    }
    let cancelled = false;
    void api
      .getPrivacyScreenStatus(privacyAuth)
      .then((st) => {
        if (!cancelled) setPrivacyStatus(st);
      })
      .catch(() => {
        if (!cancelled) setPrivacyStatus(null);
      });
    return () => {
      cancelled = true;
    };
  }, [activeRoomId, canUsePrivacyScreen, privacyAuth]);

  const handleTogglePrivacyScreen = useCallback(async () => {
    if (!privacyStatus?.supported || privacyBusy) return;
    setPrivacyBusy(true);
    try {
      const updated = await api.setPrivacyScreen(!privacyStatus.enabled, privacyAuth);
      setPrivacyStatus(updated);
    } catch (err) {
      setNotice(err instanceof Error ? err.message : t('session.privacyScreenError'));
    } finally {
      setPrivacyBusy(false);
    }
  }, [privacyStatus, privacyBusy, privacyAuth, t]);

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
    if (activeSharerId !== prev) setRemoteCursorShape(null);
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
  }, [activeSharerId, myActorId, isSharingScreen, handleStopMyScreenShare, setAnnotationTool]);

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

  // Zero-upload local WebM session recorder + full-resolution screenshot capture
  const { isRecording, recordingSec, handleToggleRecording, handleTakeScreenshot } =
    useSessionRecording({
      isHost,
      isSomeoneElseSharing,
      incomingScreenStream,
      localSharePreviewStream,
      hostRoomTitle: hostRoom?.title,
      meetLocalStream: meetLocal.localStream,
      meetPeers,
      remoteVideoRef,
      hostVideoRef,
      setNotice,
      t,
    });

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

  const handleQualityOverrideChange = useCallback((profile: string) => {
    rtcRef.current?.requestQualityOverride(profile);
  }, []);

  const [displayMatch, setDisplayMatch] = useState<{
    busy: boolean;
    restorable: boolean;
    message: string | null;
    virtualMode: DisplayMode | null;
  }>({ busy: false, restorable: false, message: null, virtualMode: null });

  useEffect(() => {
    if (!activeRoomId) return;
    setDisplayMatch({ busy: false, restorable: false, message: null, virtualMode: null });
  }, [activeRoomId]);

  const viewerHostOS = viewerSession?.remoteHostOS;
  const handleMatchScreen = useCallback(async () => {
    const client = rtcRef.current;
    if (!client) return;
    setDisplayMatch((cur) => ({ ...cur, busy: true, message: null, virtualMode: null }));
    const hostOS = viewerHostOS || (await api.getHealth().catch(() => null))?.host_os || 'darwin';
    const mode = viewerMatchMode(
      hostOS,
      window.screen.width,
      window.screen.height,
      window.devicePixelRatio || 1,
    );
    const result = await client.requestDisplayMatch({
      width: mode.width,
      height: mode.height,
      scale: mode.scale,
    });
    setDisplayMatch((cur) => ({
      busy: false,
      restorable: result?.restorable ?? cur.restorable,
      message: displayMatchMessage(result, t),
      virtualMode: result?.status === 'no_exact_mode' && result.can_create_virtual ? mode : null,
    }));
  }, [viewerHostOS, t]);

  const handleRestoreScreen = useCallback(async () => {
    const client = rtcRef.current;
    if (!client) return;
    setDisplayMatch((cur) => ({ ...cur, busy: true, message: null, virtualMode: null }));
    const result = await client.requestDisplayRestore();
    setDisplayMatch((cur) => ({
      busy: false,
      restorable: result ? result.status === 'busy' || result.status === 'failed' : cur.restorable,
      message: displayMatchMessage(result, t),
      virtualMode: null,
    }));
  }, [t]);

  const handleCreateMatchedVirtual = useCallback(async () => {
    const mode = displayMatch.virtualMode;
    if (!mode) return;
    setDisplayMatch((cur) => ({ ...cur, busy: true }));
    try {
      await displayManager.create(mode);
      setDisplayMatch((cur) => ({
        ...cur,
        busy: false,
        message: t('host.displayCreatedMatched'),
        virtualMode: null,
      }));
    } catch (err) {
      setDisplayMatch((cur) => ({
        ...cur,
        busy: false,
        message: err instanceof Error ? err.message : t('session.displayMatchFailed'),
        virtualMode: null,
      }));
    }
  }, [displayMatch.virtualMode, t]);

  // Reset default stage view & room streams when switching rooms.
  useEffect(() => {
    if (!activeRoomId) return;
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
  const hasLocalDaemon = !isHost && localDaemonStatus !== null;

  const { handleIncomingAutoClipboard } = useClipboardSync({
    isHost,
    autoClipboardActive,
    hasLocalDaemon,
    myActorId,
    viewerRoomId,
    viewerParticipantId,
    viewerToken,
    rtcRef,
  });

  // Viewer WebRTC + initial HTTP history sync (Chat & Files)
  useEffect(() => {
    if (!viewerRoomId || !viewerParticipantId || !viewerToken) return;
    setRemoteVideoReady(false);
    const auth = { participantId: viewerParticipantId, token: viewerToken };

    // Hydrate existing room chat and files immediately via room-scoped REST.
    const syncViewerHistory = () => {
      void Promise.all([
        api
          .getRoomChat(viewerRoomId, auth)
          .then((res) => setMessages(res.messages ?? []))
          .catch(() => {}),
        api
          .listRoomTransfers(viewerRoomId, viewerParticipantId, viewerToken)
          .then((res) => reconcileViewerTransfers(res.transfers ?? []))
          .catch(() => {}),
      ]);
    };
    syncViewerHistory();

    // Resilient fallback while this viewer has pending file offers awaiting host
    // approval: if a WS/DataChannel approval event is dropped during reconnect,
    // polling recovers within 2s and starts uploading automatically.
    const pendingPollTimer = window.setInterval(() => {
      if (!hasPendingViewerFiles()) return;
      void api
        .listRoomTransfers(viewerRoomId, viewerParticipantId, viewerToken)
        .then((res) => reconcileViewerTransfers(res.transfers ?? []))
        .catch(() => {});
    }, 2000);

    let lastWsState = '';
    const client = new TailAssistWebRTC({
      roomId: viewerRoomId,
      participantId: viewerParticipantId,
      token: viewerToken,
      onSnapshot: (snap) => {
        setRtcSnap(snap);
        if (snap.wsState === 'connected' && lastWsState && lastWsState !== 'connected') {
          syncViewerHistory();
        }
        lastWsState = snap.wsState;
      },
      onMeetStreams: setMeetPeers,
      onMeetLocalChange: setMeetLocal,
      onRemoteStream: (stream) => {
        setHostRemoteStream(stream);
      },
      onPeerScreenStream: handleIncomingPeerScreenStream,
      onRoomState: setRoomState,
      onRoomClosed: (reason) => {
        clearRoomParticipantSessions(viewerRoomId);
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
        handleIncomingViewerTransfer(tr);
        offerTransfer(tr);
        if (
          drawerRef.current !== 'activity' &&
          tr.sender_peer_id !== viewerParticipantId &&
          (tr.status === 'completed' || tr.status === 'offered')
        ) {
          setUnreadActivity((n) => n + 1);
        }
      },
      onAnnotation: applyIncomingAnnotation,
    });
    rtcRef.current = client;
    client.connect();
    return () => {
      window.clearInterval(pendingPollTimer);
      client.disconnect();
      rtcRef.current = null;
      setHostRemoteStream(null);
      setPeerScreenStreams({});
    };
  }, [
    viewerRoomId,
    viewerParticipantId,
    viewerToken,
    reconcileViewerTransfers,
    handleIncomingViewerTransfer,
    hasPendingViewerFiles,
    applyIncomingAnnotation,
    handleIncomingRemoteCursor,
    handleIncomingAutoClipboard,
    handleIncomingPeerScreenStream,
    handleIncomingControlRequest,
    handleIncomingPeerInput,
    offerTransfer,
  ]);

  // Surface native macOS WKWebView download completion/failure notices in the UI.
  useEffect(() => {
    const onSaved = (ev: Event) => {
      const detail = (ev as CustomEvent<{ name?: string }>).detail;
      if (detail?.name) {
        setNotice(`Saved "${detail.name}" to Downloads.`);
      }
    };
    const onFailed = (ev: Event) => {
      const detail = (ev as CustomEvent<{ name?: string; error?: string }>).detail;
      if (detail?.name) {
        setNotice(`Download failed for "${detail.name}": ${detail.error || 'unknown error'}`);
      }
    };
    window.addEventListener('tailassist:download-saved', onSaved);
    window.addEventListener('tailassist:download-failed', onFailed);
    return () => {
      window.removeEventListener('tailassist:download-saved', onSaved);
      window.removeEventListener('tailassist:download-failed', onFailed);
    };
  }, []);

  // Animated 3-second countdown & auto-exit when the Host closes the meeting or session.
  useEffect(() => {
    if (!roomClosedState) return;
    if (isPeerSharingLocalRef.current) {
      stopPeerScreenShare(false);
    }
    if (roomClosedState.secondsLeft <= 0) {
      if (viewerRoomId) {
        clearRoomParticipantSessions(viewerRoomId);
      }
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
  }, [roomClosedState, viewerRoomId, onLeaveViewer, onBackHome, stopPeerScreenShare]);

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
      clearParticipantSession(viewerRoomId, viewerParticipantId);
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
  }, [isHost, hostSignal, activeRoomId, applyIncomingAnnotation, onRoomsChanged, setTransfers]);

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
  }, [isHost, activeRoomId, setTransfers, setNativeCapture]);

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
        setPrivacyStatus((prev) => (prev ? { ...prev, enabled: false } : prev));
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

  // Safe session keyboard shortcuts, Spacebar Push-to-Talk, and Ctrl+Alt+Shift+Backspace panic cut
  const remoteControlKeyCapture = canControl && stageView === 'screen' && annotationTool === 'off';
  const stageFullscreen = useStageFullscreen(stageRef);

  useSessionShortcuts({
    isHost,
    isMeSharing,
    pttEnabled,
    remoteControlKeyCapture,
    shortcutsOpen,
    qrOpen,
    annotationTool,
    hostMeetRef,
    rtcRef,
    toggleFullscreen: stageFullscreen.toggle,
    setStageView,
    setAnnotationTool,
    setHudVisible,
    setShortcutsOpen,
    setQrOpen,
    handlePttPressChange,
    handleToggleRecording,
    handleTakeScreenshot,
    handlePanicCut,
  });

  const handleEndSession = async () => {
    if (!hostRoom) return;
    stopHostScreenShare(true);
    try {
      await api.closeRoom(hostRoom.id);
      clearRoomParticipantSessions(hostRoom.id);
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
      clearParticipantSession(viewerRoomId, viewerParticipantId);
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

  // Lock state of the host Mac this viewer controls ('unlock' = Remote unlock on).
  const viewerHostLimit = useViewerHostLock(!isHost && canControl && activeSharerId === 'p_host');

  // Bidirectional remote HID input (pointer, wheel, full keyboard capture, dynamic cursor CSS)
  const {
    sendHID,
    handlePointerMove,
    handlePointerButton,
    handleWheel,
    activeRemoteCursorCSS,
    remoteHostOS,
  } = useRemoteInput({
    isHost,
    canControl,
    isSomeoneElseSharing,
    activeSharerId,
    activeRtcClient,
    activeRtcConnected,
    stageView,
    annotationTool,
    fitMode,
    shortcutsOpen,
    qrOpen,
    roomClosed: Boolean(roomClosedState),
    hostControlLimit: viewerHostLimit,
    viewerRemoteHostOS: viewerSession?.remoteHostOS,
    remoteCursorShape,
    setRemoteCursorShape,
    stageRef,
    remoteVideoRef,
  });

  // Files dragged over the host screen can be dropped into the window under
  // the pointer. The zone pills keep priority: they stop the drop event.
  const windowDropEnabled =
    !isHost &&
    canControl &&
    activeSharerId === 'p_host' &&
    stageView === 'screen' &&
    annotationTool === 'off' &&
    viewerHostLimit === undefined &&
    transferDestinations.includes('window') &&
    Boolean(viewerRoomId && viewerParticipantId && viewerToken);
  const windowDrop = useWindowDrop({
    enabled: windowDropEnabled,
    roomId: viewerRoomId,
    participantId: viewerParticipantId,
    token: viewerToken,
    fitMode,
    stageRef,
    remoteVideoRef,
    sendHID,
  });
  const onStageDragOver = (e: DragEvent<HTMLDivElement>) => {
    handleStageDragOver(e);
    windowDrop.onDragOver(e);
  };
  const onStageDragLeave = (e: DragEvent<HTMLDivElement>) => {
    handleStageDragLeave(e);
    if (shouldClearDragOver(e.currentTarget, e.relatedTarget)) windowDrop.reset();
  };
  const onStageDrop = (e: DragEvent<HTMLDivElement>) => {
    if (!windowDropEnabled) {
      windowDrop.reset();
      handleStageDrop(e);
      return;
    }
    const { clientX, clientY } = e;
    handleWindowDrop(e, () => windowDrop.resolveDrop(clientX, clientY));
  };
  const windowBadgeText = !windowDrop.badge
    ? ''
    : windowDrop.badge.kind === 'desktop'
      ? t('session.windowDropDesktop')
      : windowDrop.badge.label
        ? t('session.windowDropPaste', { app: windowDrop.badge.label })
        : t('session.windowDropPasteHere');

  const shareUrl = hostRoom ? api.shareURL(hostRoom, tailnetStatus) : '';
  const shareIpUrl = hostRoom ? api.shareIPURL(hostRoom, tailnetStatus) : null;
  const isPublicFunnelRoom =
    hostRoom?.mode === 'guest_funnel' && Boolean(tailnetStatus?.funnel_active);
  const canEnablePublicFunnel =
    isHost &&
    !isDirectRemote &&
    hostRoom !== null &&
    hostRoom.mode !== 'direct_network' &&
    hostRoom.mode !== 'tailcat' &&
    tailnetStatus?.mode === 'tailnet' &&
    Boolean(tailnetStatus.ready) &&
    (!tailnetStatus.funnel_active || hostRoom.mode === 'private_tailnet') &&
    Boolean(tailnetStatus.capabilities?.funnel_capable) &&
    Boolean(tailnetStatus.capabilities?.https_enabled);

  const handleEnablePublicFunnel = async () => {
    if (enablingFunnel) return;
    setEnablingFunnel(true);
    try {
      await api.setTailnetFunnel({ enabled: true, room_id: hostRoom?.id });
      await onRoomsChanged?.();
    } catch {
      // Errors surface via host status refresh or Home checklist
    } finally {
      setEnablingFunnel(false);
    }
  };

  const activeSnap = isHost ? hostMeetSnap : rtcSnap;
  const rttMs =
    activeSnap.hostStats?.rtt_ms && activeSnap.hostStats.rtt_ms > 0
      ? Math.round(activeSnap.hostStats.rtt_ms)
      : activeSnap.localRttMs !== null
        ? Math.round(activeSnap.localRttMs)
        : null;

  const activeCodecLabel = useMemo(
    () =>
      resolveActiveCodecLabel(
        activeSnap.activeCodec,
        activeSnap.activeHDR,
        activeSnap.hostStats?.active_codec,
        activeSnap.hostStats?.active_hdr,
      ),
    [
      activeSnap.activeCodec,
      activeSnap.activeHDR,
      activeSnap.hostStats?.active_codec,
      activeSnap.hostStats?.active_hdr,
    ],
  );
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
  const formattedPin = formatPinCode(hostRoom?.pin);

  const inspectorTabs: InspectorTabDef[] = [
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

  const handleToggleControlAction = () => {
    if (anyControlGranted) {
      void handlePanicCut();
    } else if (otherMembers.length === 1) {
      void handleToggleControl(otherMembers[0].id, true);
    } else {
      setDrawer('people');
    }
  };

  const handleRequestControlFrom = (targetId: string, targetName: string) => {
    if (activeRtcClient?.requestControl(targetId)) {
      setControlReqSent(true);
      setNotice(`Asked ${targetName} for remote mouse & keyboard control.`);
    }
  };

  const bannerNotice =
    shareState.error ||
    peerBrowserShareState.error ||
    localDaemonStatus?.error ||
    activeSnap.error ||
    notice ||
    activeSnap.lastControlNotice ||
    null;

  return (
    <div className="flex h-full min-h-0 flex-1 flex-col overflow-hidden bg-canvas text-ink">
      {/* Slim 44px Studio Title Bar */}
      <SessionHeader
        isHost={isHost}
        isDirectRemote={isDirectRemote}
        hostRoom={hostRoom}
        viewerSession={viewerSession}
        onBackHome={onBackHome}
        activeSharerId={activeSharerId}
        activeSharerName={activeSharerName}
        activeSharerCanControl={activeSharerCanControl}
        isMeSharing={isMeSharing}
        isSomeoneElseSharing={isSomeoneElseSharing}
        activeRtcConnected={activeRtcConnected}
        connectionState={activeSnap.connectionState}
        relayed={activeSnap.relayed}
        activeCodecLabel={activeCodecLabel}
        activeStreamResLabel={activeStreamResLabel}
        rttMs={rttMs}
        roomMembers={roomMembers}
        otherMembers={otherMembers}
        myCanBeControlled={myCanBeControlled}
        anyControlGranted={anyControlGranted}
        canControl={canControl}
        controlReqSent={controlReqSent}
        hudVisible={hudVisible}
        requirePin={requirePin}
        togglingPin={togglingPin}
        formattedPin={formattedPin}
        copiedKey={copiedKey}
        shareUrl={shareUrl}
        shareIpUrl={shareIpUrl}
        isPublicFunnelRoom={isPublicFunnelRoom}
        canEnablePublicFunnel={canEnablePublicFunnel}
        enablingFunnel={enablingFunnel}
        drawer={drawer}
        shortcutsOpen={shortcutsOpen}
        inspectorTabs={inspectorTabs}
        privacyScreenSupported={Boolean(privacyStatus?.supported)}
        privacyScreenEnabled={Boolean(privacyStatus?.enabled)}
        privacyScreenBusy={privacyBusy}
        privacyScreenHint={privacyStatus?.hint}
        t={t}
        onCopy={(key, text) => void handleCopy(key, text)}
        onToggleRequirePin={() => void handleToggleRequirePin()}
        onEnablePublicFunnel={() => void handleEnablePublicFunnel()}
        onOpenQr={() => setQrOpen(true)}
        onAllowControlQuick={() => {
          if (otherMembers.length === 1) {
            void handleToggleControl(otherMembers[0].id, true);
          } else {
            setDrawer('people');
          }
        }}
        onPanicCut={() => void handlePanicCut()}
        onRequestControl={() => handleRequestControlFrom(activeSharerId, activeSharerName)}
        onToggleHud={() => setHudVisible((v) => !v)}
        onTogglePrivacyScreen={() => void handleTogglePrivacyScreen()}
        onOpenDrawerTab={(tab) => openDrawer(tab)}
        onToggleShortcuts={() => setShortcutsOpen((v) => !v)}
        onToggleInspector={() => setDrawer((curr) => (curr ? null : defaultDrawerTab))}
      />

      {/* Inline Hairline Notification Strips */}
      <SessionBanners
        isHost={isHost}
        isMeSharing={isMeSharing}
        pendingGuests={pendingGuests}
        controlRequests={controlRequests}
        incomingFileOffers={incomingFileOffers}
        busyId={busyId}
        bannerNotice={bannerNotice}
        iceUdpHintVisible={iceUdpHintVisible}
        connectionState={rtcSnap.connectionState}
        iceState={rtcSnap.iceState}
        t={t}
        onApproveGuest={(id, grant) => void handleApprove(id, grant)}
        onRevokeGuest={(id) => void handleRevoke(id)}
        onAllowControlRequest={(id) => void handleToggleControl(id, true)}
        onDismissControlRequest={(id) =>
          setControlRequests((prev) => prev.filter((r) => r.participantId !== id))
        }
        onHostTransferDecision={(id, accept) => void handleHostTransferDecision(id, accept)}
        onDismissNotice={() => setNotice(null)}
      />

      {/* Unified Meet-First + Bidirectional Screen Share Stage + Collapsible Right Inspector Rail */}
      <div className="flex min-h-0 flex-1 flex-col overflow-hidden lg:flex-row">
        <div
          ref={stageRef}
          role="application"
          aria-label="Meeting and remote screen stage"
          onDragOver={onStageDragOver}
          onDragLeave={onStageDragLeave}
          onDrop={onStageDrop}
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
          className={`flex min-h-0 flex-1 select-none items-center justify-center overflow-hidden bg-stage pb-16 transition ${
            stageFullscreen.immersive ? 'fixed inset-0 z-[70]' : 'relative'
          } ${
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
          {!isHost &&
            rtcSnap.recentLockedPointerMove &&
            (!activeSharerId || activeSharerId === 'p_host') && (
              <div
                role="status"
                className="pointer-events-none absolute bottom-20 z-20 mx-3 max-w-md rounded-lg border border-line-strong bg-dock px-3 py-2 text-center text-xs text-ink shadow-md"
              >
                {t('session.lockedPointerMoved')}
              </div>
            )}

          {viewerHostLimit === 'unlock' && stageView === 'screen' && (
            <div
              role="status"
              className="pointer-events-none absolute bottom-20 z-20 mx-3 max-w-md rounded-lg border border-line-strong bg-dock px-3 py-1.5 text-center text-xs text-ink shadow-md"
            >
              {t('session.remoteUnlockNotice')}
            </div>
          )}

          {!isHost && (
            <ClipboardDownloadPill
              offer={clipboardOffer}
              t={t}
              onDownload={downloadClipboardOffer}
              onDismiss={dismissOffer}
            />
          )}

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
                  platform={hostPlatformFromOS(remoteHostOS)}
                  cursorShape={remoteCursorShape?.shape}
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
                <RemoteScreenIndicators
                  activeSharerName={activeSharerName}
                  canControl={canControl}
                  annotationTool={annotationTool}
                  dualCursorActive={dualCursorActive}
                  remoteVideoReady={remoteVideoReady}
                  iceUdpHintVisible={iceUdpHintVisible}
                  t={t}
                  onResumeControl={() => setAnnotationTool('off')}
                />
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
                <LocalShareStageOverlay
                  isHost={isHost}
                  isDirectRemote={isDirectRemote}
                  anyControlGranted={anyControlGranted}
                  inAppHudHidden={inAppHudHidden}
                  inAppHudSec={inAppHudSec}
                  myGrantedControllers={myGrantedControllers}
                  roomMembers={roomMembers}
                  otherMembersCount={otherMembers.length}
                  myCanBeControlled={myCanBeControlled}
                  hasLocalPreviewStream={Boolean(localSharePreviewStream)}
                  nativeCapture={nativeCapture}
                  localDaemonStatus={localDaemonStatus}
                  onSetHudHidden={setInAppHudHidden}
                  onClearAnnotations={handleClearAnnotations}
                  onPanicCut={() => void handlePanicCut()}
                  onToggleControlAction={handleToggleControlAction}
                  onSwitchDisplay={() => setDrawer('capture')}
                  onStopShare={() => handleStopMyScreenShare(true)}
                />
              </>
            ) : (
              <EmptyScreenStage
                shareStarting={shareStarting}
                onStartShare={() => void handleStartMyScreenShare()}
                onBackToGrid={() => setStageView('grid')}
              />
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

          <StageDragOverlay
            visible={dragOver}
            isHost={isHost}
            transferDestinations={transferDestinations}
            dropDestination={dropDestination}
            onSelectDestination={setDropDestination}
            onDropFiles={handleDropFiles}
            windowDropActive={windowDropEnabled}
            windowBadge={windowDrop.badge}
            windowBadgeText={windowBadgeText}
          />

          {displayMatch.message && (
            <DisplayMatchNotice
              message={displayMatch.message}
              offerVirtual={Boolean(displayMatch.virtualMode)}
              busy={displayMatch.busy}
              t={t}
              onCreateVirtual={() => void handleCreateMatchedVirtual()}
              onDismiss={() =>
                setDisplayMatch((cur) => ({ ...cur, message: null, virtualMode: null }))
              }
            />
          )}

          {/* Unified Floating Meet Actions Dock (Host A AND Joined Member B!) */}
          <FloatingControlDock
            isHost={isHost}
            meetLocal={meetLocal}
            shareStarting={shareStarting}
            isMeSharing={isMeSharing}
            isSomeoneElseSharing={isSomeoneElseSharing}
            activeSharerId={activeSharerId}
            otherMembersCount={otherMembers.length}
            myCanBeControlled={myCanBeControlled}
            anyControlGranted={anyControlGranted}
            audioMuted={audioMuted}
            annotationTool={annotationTool}
            hasAnnotationContent={annotationStoreRef.current.hasContent()}
            annotationColor={annotationColor}
            fitMode={fitMode}
            stageView={stageView}
            isRecording={isRecording}
            recordingSec={recordingSec}
            qualityOverride={rtcSnap.qualityOverride || 'auto'}
            displayMatchAvailable={!isHost && activeSharerId === 'p_host' && canControl}
            displayMatchBusy={displayMatch.busy}
            displayMatchRestorable={displayMatch.restorable}
            onMatchScreen={() => void handleMatchScreen()}
            onRestoreScreen={() => void handleRestoreScreen()}
            secureAttentionAvailable={
              !isHost &&
              activeSharerId === 'p_host' &&
              canControl &&
              Boolean(roomState?.secure_attention)
            }
            onSecureAttention={() => {
              rtcRef.current?.sendInput({ kind: 'secure_attention' });
            }}
            canLeaveViewer={Boolean(onLeaveViewer)}
            privacyScreenSupported={Boolean(privacyStatus?.supported)}
            privacyScreenEnabled={Boolean(privacyStatus?.enabled)}
            privacyScreenBusy={privacyBusy}
            privacyScreenHint={privacyStatus?.hint}
            t={t}
            onToggleMic={handleToggleMeetMic}
            onToggleCam={handleToggleMeetCam}
            onToggleShare={() =>
              isMeSharing ? handleStopMyScreenShare(true) : void handleStartMyScreenShare()
            }
            onToggleControlAction={handleToggleControlAction}
            onToggleAudioMuted={() => setAudioMuted((m) => !m)}
            onTogglePrivacyScreen={() => void handleTogglePrivacyScreen()}
            onToggleAnnotationTool={(tool) => {
              setStageView('screen');
              setAnnotationTool((cur) => (cur === tool ? 'off' : tool));
            }}
            onCycleAnnotationColor={cycleAnnotationColor}
            onUndoAnnotation={handleUndoAnnotation}
            onClearAnnotations={handleClearAnnotations}
            onToggleFitMode={() => setFitMode((m) => (m === 'fit' ? 'native' : 'fit'))}
            onSelectStageView={setStageView}
            onToggleRecording={() => void handleToggleRecording()}
            onTakeScreenshot={() => void handleTakeScreenshot()}
            onQualityOverrideChange={handleQualityOverrideChange}
            fullscreenActive={stageFullscreen.active}
            onFullscreen={stageFullscreen.toggle}
            onEndSession={() => void handleEndSession()}
            onLeaveSession={handleLeaveSession}
          />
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
              <PeopleControlPanel
                isHost={isHost}
                isDirectRemote={isDirectRemote}
                hostRoom={hostRoom}
                roomMembers={roomMembers}
                myActorId={myActorId}
                activeSharerId={activeSharerId}
                activeSharerName={activeSharerName}
                activeSharerCanControl={activeSharerCanControl}
                activeSharerGrants={activeSharerGrants}
                myGrantedControllers={myGrantedControllers}
                isMeSharing={isMeSharing}
                isSomeoneElseSharing={isSomeoneElseSharing}
                shareStarting={shareStarting}
                localDaemonStatus={localDaemonStatus}
                localInputReady={localInputReady}
                inputBackend={inputBackend}
                inputHint={inputHint}
                roomStats={roomStats}
                requirePin={requirePin}
                togglingPin={togglingPin}
                formattedPin={formattedPin}
                meetLocal={meetLocal}
                myCanBeControlled={myCanBeControlled}
                canControl={canControl}
                busyId={busyId}
                controlReqSent={controlReqSent}
                onStartShare={() => void handleStartMyScreenShare()}
                onStopShare={() => handleStopMyScreenShare(true)}
                onToggleRequirePin={() => void handleToggleRequirePin()}
                onToggleControl={(id, nextGrant) => void handleToggleControl(id, nextGrant)}
                onRequestControl={handleRequestControlFrom}
                onRevoke={(id) => void handleRevoke(id)}
              />
            )}

            {drawer === 'activity' && (
              <ChatSidebar
                isHost={isHost}
                viewerRoomId={viewerRoomId}
                viewerParticipantId={viewerParticipantId}
                viewerToken={viewerToken}
                autoClipboardActive={autoClipboardActive}
                unifiedFeed={unifiedFeed}
                chatDraft={chatDraft}
                pendingAttachments={pendingAttachments}
                chatSending={chatSending}
                uploadingName={uploadingName}
                downloadingTransferIds={downloadingTransferIds}
                fileInputRef={fileInputRef}
                chatInputRef={chatInputRef}
                chatEndRef={chatEndRef}
                onDragOver={handleStageDragOver}
                onDragLeave={handleStageDragLeave}
                onDrop={handleStageDrop}
                onAddPendingFiles={addPendingFiles}
                onRemovePendingAttachment={removePendingAttachment}
                onKeepConvertedPasteAsInlineText={keepConvertedPasteAsInlineText}
                onChatDraftChange={(val, target) => {
                  setChatDraft(val);
                  resizeChatInput(target);
                }}
                onChatPaste={handleChatPaste}
                onSendChat={(e) => void handleSendChat(e)}
                onHostDownloadNotice={(fileName) => setNotice(`Downloading "${fileName}"…`)}
                onDownloadRoomTransfer={(tr) => void handleDownloadRoomTransfer(tr)}
                onCancelTransfer={(id) => void handleCancelTransfer(id)}
                onHostTransferDecision={(id, accept) => void handleHostTransferDecision(id, accept)}
              />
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
      {isHost && hostRoom && (
        <QrInviteDialog
          open={qrOpen}
          shareUrl={shareUrl}
          shareIpUrl={shareIpUrl}
          requirePin={requirePin}
          rawPin={hostRoom.pin ?? ''}
          formattedPin={formattedPin}
          copiedKey={copiedKey}
          onCopy={(key, text) => void handleCopy(key, text)}
          onClose={() => setQrOpen(false)}
        />
      )}

      {/* Animated Countdown Overlay when Host Ends the Meeting or Session */}
      <RoomClosedDialog
        roomClosedState={roomClosedState}
        onReturnNow={() => {
          if (viewerRoomId) {
            clearRoomParticipantSessions(viewerRoomId);
          }
          if (onLeaveViewer) {
            onLeaveViewer();
          } else {
            onBackHome?.();
          }
        }}
      />
    </div>
  );
}
