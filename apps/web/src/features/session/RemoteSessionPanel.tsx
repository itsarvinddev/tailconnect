import type { CaptureStatusResponse, InputEvent, Room } from '@tailassist/protocol';
import {
  Activity,
  ClipboardCheck,
  Expand,
  Gauge,
  Keyboard,
  Maximize2,
  Monitor,
  MousePointer2,
  OctagonAlert,
  Play,
  Plug,
  PlugZap,
  ShieldCheck,
  Square,
  Volume2,
  VolumeX,
} from 'lucide-react';
import { useEffect, useMemo, useRef, useState } from 'react';
import { api } from '../../lib/api';
import {
  browserButtonToProtocol,
  browserKeyToHID,
  extractModifiers,
  normalizePointerInViewport,
} from '../../lib/hid';
import {
  DATA_CHANNEL_LABELS,
  TailAssistWebRTC,
  type WebRTCSessionSnapshot,
} from '../../lib/webrtc';

interface RemoteSessionPanelProps {
  rooms?: Room[];
  guestSession?: {
    roomId: string;
    participantId: string;
    token: string;
    roomTitle?: string;
  } | null;
  onRoomsChanged?: () => Promise<void>;
}

const QUALITY_OPTIONS = [
  { id: 'auto', label: 'Auto Adaptive' },
  { id: '4k_60', label: '4K · 60fps' },
  { id: '1080p_30', label: '1080p · 30fps' },
  { id: '720p_15', label: '720p · 15fps' },
  { id: 'static_clarity', label: 'Static Clarity' },
] as const;

const MODIFIER_KEYS = [
  { id: 'ctrl', label: 'Ctrl' },
  { id: 'alt', label: 'Alt' },
  { id: 'meta', label: 'Super / ⌘' },
  { id: 'shift', label: 'Shift' },
] as const;

const INITIAL_SNAPSHOT: WebRTCSessionSnapshot = {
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

export function RemoteSessionPanel({
  rooms = [],
  guestSession = null,
  onRoomsChanged,
}: RemoteSessionPanelProps) {
  const [selectedRoomId, setSelectedRoomId] = useState<string>('');
  const [selectedPeerId, setSelectedPeerId] = useState<string>('p_host');
  const [captureStatus, setCaptureStatus] = useState<CaptureStatusResponse | null>(null);
  const [selectedDisplayId, setSelectedDisplayId] = useState<string>('display-0');
  const [captureBusy, setCaptureBusy] = useState(false);
  const [excludeMeetAudio, setExcludeMeetAudio] = useState(true);
  const [clipboardSync, setClipboardSync] = useState(true);
  const [fitMode, setFitMode] = useState<'fit' | 'native'>('fit');
  const [stickyMods, setStickyMods] = useState<string[]>([]);
  const [cursorCoords, setCursorCoords] = useState<{ x: number; y: number } | null>(null);
  const [inputSentCount, setInputSentCount] = useState(0);
  const [hasRemoteVideo, setHasRemoteVideo] = useState(false);
  const [busyAction, setBusyAction] = useState(false);
  const [actionNotice, setActionNotice] = useState<string | null>(null);
  const [snap, setSnap] = useState<WebRTCSessionSnapshot>(INITIAL_SNAPSHOT);

  const rtcRef = useRef<TailAssistWebRTC | null>(null);
  const videoRef = useRef<HTMLVideoElement | null>(null);
  const viewportRef = useRef<HTMLDivElement | null>(null);
  const keyTrapRef = useRef<HTMLInputElement | null>(null);
  const lastMoveSentRef = useRef<number>(0);

  const activeRoom = useMemo(() => {
    if (guestSession) return null;
    return rooms.find((r) => r.id === selectedRoomId) ?? rooms[0] ?? null;
  }, [guestSession, rooms, selectedRoomId]);

  const approvedParticipants = useMemo(
    () => (activeRoom?.participants ?? []).filter((p) => p.approval_state === 'approved'),
    [activeRoom],
  );

  // Keep selectedPeerId aligned with available approved participants in host mode.
  useEffect(() => {
    if (guestSession || !activeRoom) return;
    if (!approvedParticipants.some((p) => p.id === selectedPeerId)) {
      const nonHost = approvedParticipants.find((p) => p.role !== 'host');
      setSelectedPeerId(nonHost?.id ?? 'p_host');
    }
  }, [guestSession, activeRoom, approvedParticipants, selectedPeerId]);

  // Auto-connect immediately in Guest Session mode once approved.
  useEffect(() => {
    if (!guestSession) return;
    const client = new TailAssistWebRTC({
      roomId: guestSession.roomId,
      participantId: guestSession.participantId,
      token: guestSession.token,
      onSnapshot: setSnap,
      onRemoteStream: (stream) => {
        setHasRemoteVideo(stream.getVideoTracks().length > 0);
        if (videoRef.current) {
          videoRef.current.srcObject = stream;
        }
      },
    });
    rtcRef.current = client;
    client.connect();
    return () => {
      client.disconnect();
      rtcRef.current = null;
    };
  }, [guestSession]);

  // Load host display & encoder capabilities in host mode.
  useEffect(() => {
    if (guestSession) return;
    let active = true;
    const loadCap = async () => {
      try {
        const st = await api.getCaptureStatus();
        if (!active) return;
        setCaptureStatus(st);
        if (st.active_display_id) {
          setSelectedDisplayId(st.active_display_id);
        } else if (st.displays[0]?.id) {
          setSelectedDisplayId(st.displays[0].id);
        }
      } catch {
        // Ignore if backend is offline
      }
    };
    void loadCap();
    const timer = window.setInterval(() => void loadCap(), 6000);
    return () => {
      active = false;
      window.clearInterval(timer);
    };
  }, [guestSession]);

  // Cleanup on unmount in host mode, and release held remote buttons/keys on window blur
  // so no mouse button or modifier key can ever stay latched when focus leaves the tab.
  useEffect(() => {
    const handleBlur = () => {
      if (rtcRef.current && snap.inputGranted) {
        rtcRef.current.sendInput({ kind: 'release_all' });
      }
    };
    window.addEventListener('blur', handleBlur);
    return () => {
      window.removeEventListener('blur', handleBlur);
    };
  }, [snap.inputGranted]);

  useEffect(() => {
    return () => {
      rtcRef.current?.disconnect();
      rtcRef.current = null;
    };
  }, []);

  const isConnected = snap.connectionState === 'connected';
  const isConnecting =
    snap.connectionState === 'connecting' ||
    snap.wsState === 'connecting' ||
    snap.wsState === 'reconnecting';

  const handleToggleCapture = async () => {
    if (guestSession || captureBusy) return;
    setCaptureBusy(true);
    setActionNotice(null);
    try {
      const next = captureStatus?.streaming
        ? await api.stopCapture()
        : await api.startCapture({
            display_id: selectedDisplayId,
            target_fps: 30,
            exclude_self_audio: excludeMeetAudio,
            allow_test_pattern: captureStatus?.display_server === 'headless',
          });
      setCaptureStatus(next);
      setActionNotice(
        next.streaming
          ? `Streaming ${next.active_display_id} (${next.backend}) with ${next.audio_exclusion_mode}`
          : 'Screen capture stopped',
      );
    } catch (err) {
      setActionNotice(err instanceof Error ? err.message : 'Capture toggle failed');
    } finally {
      setCaptureBusy(false);
    }
  };

  const handleToggleConnect = () => {
    if (isConnected || isConnecting) {
      rtcRef.current?.disconnect();
      rtcRef.current = null;
      setHasRemoteVideo(false);
      setSnap(INITIAL_SNAPSHOT);
      return;
    }

    const roomId = guestSession?.roomId ?? activeRoom?.id;
    const token = guestSession?.token ?? activeRoom?.token;
    const participantId = guestSession?.participantId ?? selectedPeerId;
    if (!roomId || !token || !participantId) {
      setActionNotice('Create an active room on the Host Dashboard first to connect WebRTC.');
      return;
    }

    setActionNotice(null);
    const client = new TailAssistWebRTC({
      roomId,
      participantId,
      token,
      onSnapshot: setSnap,
      onRemoteStream: (stream) => {
        setHasRemoteVideo(stream.getVideoTracks().length > 0);
        if (videoRef.current) {
          videoRef.current.srcObject = stream;
        }
      },
    });
    rtcRef.current = client;
    client.connect();
  };

  const handleHostToggleInputGrant = async () => {
    if (!activeRoom || busyAction) return;
    setBusyAction(true);
    setActionNotice(null);
    try {
      const target = approvedParticipants.find((p) => p.id === selectedPeerId);
      if (!target) return;
      const nextGrant = !target.input_granted;
      await api.updatePermission(activeRoom.id, {
        participant_id: target.id,
        grant_input: nextGrant,
      });
      await onRoomsChanged?.();
      setActionNotice(
        nextGrant
          ? `Granted HID input control to ${target.display_name}`
          : `Switched ${target.display_name} to View-Only`,
      );
    } catch (err) {
      setActionNotice(err instanceof Error ? err.message : 'Failed to update permission');
    } finally {
      setBusyAction(false);
    }
  };

  const handlePanicCut = async () => {
    setBusyAction(true);
    setActionNotice(null);
    try {
      const res = await api.panicRevoke();
      await onRoomsChanged?.();
      setStickyMods([]);
      setActionNotice(
        `Panic Cut #${res.panic_count}: revoked ${res.revoked_peers} grant(s) and flushed all held keys.`,
      );
    } catch (err) {
      setActionNotice(err instanceof Error ? err.message : 'Panic revoke failed');
    } finally {
      setBusyAction(false);
    }
  };

  const activeParticipantId = guestSession?.participantId ?? selectedPeerId;
  const canSendRemoteHID = isConnected && snap.inputGranted && activeParticipantId !== 'p_host';

  const sendInputEvent = (ev: InputEvent) => {
    if (!rtcRef.current || !canSendRemoteHID) return;
    if (rtcRef.current.sendInput(ev)) {
      setInputSentCount((c) => c + 1);
    }
  };

  const handlePointerMove = (e: React.PointerEvent<HTMLDivElement>) => {
    const rect = e.currentTarget.getBoundingClientRect();
    const vid = videoRef.current;
    const coords = normalizePointerInViewport(
      e.clientX,
      e.clientY,
      rect,
      vid?.videoWidth ?? 0,
      vid?.videoHeight ?? 0,
    );
    setCursorCoords(coords);

    if (!canSendRemoteHID) return;
    const now = performance.now();
    if (now - lastMoveSentRef.current < 16) return; // ~60Hz throttle
    lastMoveSentRef.current = now;
    sendInputEvent({
      kind: 'mouse_move',
      display_id: 'display-0',
      x: coords.x,
      y: coords.y,
    });
  };

  const handlePointerButton = (e: React.PointerEvent<HTMLDivElement>, pressed: boolean) => {
    if (!canSendRemoteHID) return;
    if (pressed) {
      try {
        e.currentTarget.setPointerCapture(e.pointerId);
      } catch {
        // Synthetic pointer events may not support capture
      }
    } else {
      try {
        if (e.currentTarget.hasPointerCapture(e.pointerId)) {
          e.currentTarget.releasePointerCapture(e.pointerId);
        }
      } catch {
        // Ignore
      }
    }
    const rect = e.currentTarget.getBoundingClientRect();
    const vid = videoRef.current;
    const coords = normalizePointerInViewport(
      e.clientX,
      e.clientY,
      rect,
      vid?.videoWidth ?? 0,
      vid?.videoHeight ?? 0,
    );
    sendInputEvent({
      kind: 'mouse_button',
      display_id: 'display-0',
      x: coords.x,
      y: coords.y,
      button: browserButtonToProtocol(e.button),
      pressed,
      modifiers: extractModifiers(e, stickyMods),
    });
  };

  const handleWheel = (e: React.WheelEvent<HTMLDivElement>) => {
    sendInputEvent({
      kind: 'mouse_wheel',
      display_id: 'display-0',
      delta_x: Math.round(e.deltaX),
      delta_y: Math.round(e.deltaY),
    });
  };

  const handleKey = (e: React.KeyboardEvent<HTMLInputElement>, pressed: boolean) => {
    const hid = browserKeyToHID(e.code);
    if (!hid) return;
    e.preventDefault();
    sendInputEvent({
      kind: pressed ? 'key_down' : 'key_up',
      hid_code: hid,
      modifiers: extractModifiers(e, stickyMods),
    });
  };

  const handleQuickKey = (code: string) => {
    const hid = browserKeyToHID(code);
    if (!hid) return;
    sendInputEvent({ kind: 'key_down', hid_code: hid, modifiers: stickyMods });
    sendInputEvent({ kind: 'key_up', hid_code: hid, modifiers: stickyMods });
  };

  const handleToggleFullscreen = async () => {
    if (!viewportRef.current) return;
    if (document.fullscreenElement) {
      await document.exitFullscreen();
    } else {
      await viewportRef.current.requestFullscreen();
    }
  };

  const rttDisplay =
    snap.hostStats?.rtt_ms && snap.hostStats.rtt_ms > 0
      ? `${snap.hostStats.rtt_ms.toFixed(1)} ms`
      : snap.localRttMs !== null
        ? `${snap.localRttMs.toFixed(1)} ms`
        : '—';

  const activeProfile =
    snap.qualityOverride !== 'auto'
      ? snap.qualityOverride
      : (snap.hostStats?.quality_profile ?? '4k_60');

  const isRelayed = snap.hostStats?.relayed_via_derp || snap.relayed;
  const selectedParticipant = approvedParticipants.find((p) => p.id === selectedPeerId);

  return (
    <section className="space-y-4">
      {/* Top Control & Session Bar */}
      <div className="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-slate-800/80 bg-slate-900/70 px-5 py-3.5">
        <div className="flex flex-wrap items-center gap-3">
          <Monitor className="h-5 w-5 text-sky-400" />
          <div>
            <h2 className="text-sm font-semibold text-white">
              {guestSession?.roomTitle
                ? `Remote Session — ${guestSession.roomTitle}`
                : 'Live WebRTC Remote Desktop'}
            </h2>
            <p className="text-xs text-slate-400">
              Pion WebRTC v4 · 5 SCTP DataChannels · Normalized HID input guarded by{' '}
              <span className="font-mono text-sky-300">PermissionGuard</span>
            </p>
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          {!guestSession && rooms.length > 0 && (
            <>
              <select
                aria-label="Select active room"
                value={activeRoom?.id ?? ''}
                onChange={(e) => setSelectedRoomId(e.target.value)}
                className="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-xs text-slate-200 focus:border-sky-500 focus:outline-none"
              >
                {rooms.map((r) => (
                  <option key={r.id} value={r.id}>
                    {r.title} ({r.id})
                  </option>
                ))}
              </select>

              <select
                aria-label="Select participant session"
                value={selectedPeerId}
                onChange={(e) => setSelectedPeerId(e.target.value)}
                className="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-xs text-slate-200 focus:border-sky-500 focus:outline-none"
              >
                {approvedParticipants.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.display_name} ({p.input_granted ? 'control' : 'view-only'})
                  </option>
                ))}
              </select>
            </>
          )}

          {!guestSession && captureStatus && (
            <>
              {captureStatus.displays.length > 0 && (
                <select
                  aria-label="Select host display"
                  value={selectedDisplayId}
                  onChange={(e) => setSelectedDisplayId(e.target.value)}
                  className="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-xs text-slate-200 focus:border-sky-500 focus:outline-none"
                >
                  {captureStatus.displays.map((d) => (
                    <option key={d.id} value={d.id}>
                      {d.name} ({d.width}×{d.height}
                      {d.scale > 1 ? ` @${d.scale}x` : ''})
                    </option>
                  ))}
                </select>
              )}

              <button
                type="button"
                disabled={captureBusy || !captureStatus.capture_ready}
                onClick={() => void handleToggleCapture()}
                className={`inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-semibold transition disabled:opacity-50 ${
                  captureStatus.streaming
                    ? 'border-emerald-500/40 bg-emerald-500/15 text-emerald-200 hover:bg-emerald-500/25'
                    : 'border-sky-500/40 bg-sky-500/10 text-sky-200 hover:bg-sky-500/20'
                }`}
              >
                {captureStatus.streaming ? (
                  <Square className="h-3 w-3" />
                ) : (
                  <Play className="h-3 w-3" />
                )}
                {captureStatus.streaming
                  ? `Streaming (${captureStatus.frames_sent}f)`
                  : 'Start Screen Stream'}
              </button>
            </>
          )}

          <button
            type="button"
            onClick={handleToggleConnect}
            className={`inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-xs font-semibold transition ${
              isConnected
                ? 'border border-emerald-500/40 bg-emerald-500/15 text-emerald-200 hover:bg-emerald-500/25'
                : 'bg-sky-500 text-slate-950 hover:bg-sky-400'
            }`}
          >
            {isConnected ? <PlugZap className="h-3.5 w-3.5" /> : <Plug className="h-3.5 w-3.5" />}
            {isConnected ? 'Disconnect WebRTC' : isConnecting ? 'Connecting...' : 'Connect WebRTC'}
          </button>

          {!guestSession && selectedParticipant && (
            <button
              type="button"
              disabled={busyAction || selectedParticipant.role === 'host'}
              title={
                selectedParticipant.role === 'host'
                  ? 'Local host preview never injects HID events into itself to prevent mouse/click feedback loops'
                  : 'Toggle remote mouse/keyboard control for this participant'
              }
              onClick={() => void handleHostToggleInputGrant()}
              className={`inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium transition disabled:cursor-not-allowed disabled:opacity-60 ${
                selectedParticipant.role === 'host'
                  ? 'border-slate-700 bg-slate-900 text-slate-400'
                  : selectedParticipant.input_granted
                    ? 'border-amber-500/40 bg-amber-500/15 text-amber-200'
                    : 'border-slate-700 bg-slate-800 text-slate-300 hover:border-slate-600'
              }`}
            >
              <MousePointer2 className="h-3.5 w-3.5" />
              {selectedParticipant.role === 'host'
                ? 'Local Preview (Safe)'
                : selectedParticipant.input_granted
                  ? 'Input: Granted'
                  : 'Input: View-Only'}
            </button>
          )}

          {!guestSession && (
            <button
              type="button"
              disabled={busyAction}
              onClick={() => void handlePanicCut()}
              className="inline-flex items-center gap-1.5 rounded-lg bg-rose-600 px-3 py-1.5 text-xs font-semibold text-white transition hover:bg-rose-500 disabled:opacity-50"
            >
              <OctagonAlert className="h-3.5 w-3.5" />
              Panic Cut
            </button>
          )}
        </div>
      </div>

      {/* Transport & Adaptive Quality HUD Strip */}
      <div className="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-slate-800/80 bg-slate-900/50 px-4 py-2.5 text-xs">
        <div className="flex flex-wrap items-center gap-2.5">
          <span
            className={`inline-flex items-center gap-1.5 rounded-full border px-2.5 py-0.5 font-medium ${
              isConnected
                ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-300'
                : 'border-slate-700 bg-slate-950 text-slate-400'
            }`}
          >
            <Activity className="h-3 w-3" />
            WebRTC: {snap.connectionState}
          </span>

          <span
            className={`inline-flex items-center gap-1 rounded-full border px-2.5 py-0.5 font-mono text-[11px] ${
              isRelayed
                ? 'border-amber-500/30 bg-amber-500/10 text-amber-300'
                : 'border-sky-500/30 bg-sky-500/10 text-sky-300'
            }`}
          >
            {isRelayed ? 'DERP / Relay' : 'Direct P2P'}
            {snap.localCandidateType ? ` (${snap.localCandidateType})` : ''}
          </span>

          <span className="inline-flex items-center gap-1 rounded-full border border-slate-800 bg-slate-950 px-2.5 py-0.5 font-mono text-[11px] text-slate-300">
            <Gauge className="h-3 w-3 text-sky-400" />
            RTT: {rttDisplay} · {activeProfile}
          </span>

          {captureStatus && (
            <span className="inline-flex items-center gap-1 rounded-full border border-slate-800 bg-slate-950 px-2.5 py-0.5 font-mono text-[11px] text-slate-400">
              Audio Exclusion: {captureStatus.audio_exclusion_mode} (PID{' '}
              {captureStatus.excluded_pid})
            </span>
          )}

          <span
            className={`inline-flex items-center gap-1 rounded-full border px-2.5 py-0.5 text-[11px] font-medium ${
              snap.inputGranted
                ? 'border-amber-500/40 bg-amber-500/15 text-amber-200'
                : 'border-emerald-500/30 bg-emerald-500/10 text-emerald-300'
            }`}
          >
            <ShieldCheck className="h-3 w-3" />
            {snap.inputGranted ? 'Control Granted' : 'View-Only Guard'}
          </span>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <select
            aria-label="Video quality ladder"
            value={snap.qualityOverride}
            onChange={(e) => rtcRef.current?.requestQualityOverride(e.target.value)}
            className="rounded-lg border border-slate-800 bg-slate-950 px-2 py-1 text-[11px] text-slate-200"
          >
            {QUALITY_OPTIONS.map((q) => (
              <option key={q.id} value={q.id}>
                {q.label}
              </option>
            ))}
          </select>

          <button
            type="button"
            onClick={() => setExcludeMeetAudio((v) => !v)}
            className={`inline-flex items-center gap-1 rounded-lg border px-2.5 py-1 text-[11px] font-medium ${
              excludeMeetAudio
                ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-300'
                : 'border-slate-800 bg-slate-950 text-slate-400'
            }`}
          >
            {excludeMeetAudio ? <VolumeX className="h-3 w-3" /> : <Volume2 className="h-3 w-3" />}
            Echo Exclusion
          </button>

          <button
            type="button"
            onClick={() => setClipboardSync((v) => !v)}
            className={`inline-flex items-center gap-1 rounded-lg border px-2.5 py-1 text-[11px] font-medium ${
              clipboardSync
                ? 'border-sky-500/30 bg-sky-500/10 text-sky-300'
                : 'border-slate-800 bg-slate-950 text-slate-400'
            }`}
          >
            <ClipboardCheck className="h-3 w-3" />
            Clipboard Guard
          </button>

          <button
            type="button"
            onClick={() => setFitMode((m) => (m === 'fit' ? 'native' : 'fit'))}
            className="inline-flex items-center gap-1 rounded-lg border border-slate-800 bg-slate-950 px-2.5 py-1 text-[11px] text-slate-300 hover:border-slate-700"
          >
            <Expand className="h-3 w-3" />
            {fitMode === 'fit' ? 'Fit' : '1:1'}
          </button>

          <button
            type="button"
            onClick={() => void handleToggleFullscreen()}
            className="inline-flex items-center gap-1 rounded-lg border border-slate-800 bg-slate-950 px-2.5 py-1 text-[11px] text-slate-300 hover:border-slate-700"
          >
            <Maximize2 className="h-3 w-3" />
            Fullscreen
          </button>
        </div>
      </div>

      {(actionNotice || snap.lastControlNotice || snap.error) && (
        <div
          className={`rounded-xl border px-4 py-2.5 text-xs ${
            snap.error
              ? 'border-rose-500/30 bg-rose-500/10 text-rose-200'
              : 'border-sky-500/30 bg-sky-500/10 text-sky-200'
          }`}
        >
          {snap.error ?? actionNotice ?? snap.lastControlNotice}
        </div>
      )}

      {/* Interactive WebRTC Viewport */}
      <div
        ref={viewportRef}
        role="application"
        aria-label="Remote desktop interactive viewport"
        onPointerMove={handlePointerMove}
        onPointerDown={(e) => {
          keyTrapRef.current?.focus();
          handlePointerButton(e, true);
        }}
        onPointerUp={(e) => handlePointerButton(e, false)}
        onPointerCancel={() => {
          if (canSendRemoteHID) {
            sendInputEvent({ kind: 'release_all' });
          }
        }}
        onContextMenu={(e) => e.preventDefault()}
        onWheel={handleWheel}
        className="relative flex aspect-video w-full select-none flex-col items-center justify-center overflow-hidden rounded-2xl border border-slate-800 bg-gradient-to-br from-slate-950 via-slate-900 to-slate-950 focus-within:border-sky-500/70 focus-within:ring-2 focus-within:ring-sky-500/20"
      >
        {/* Focusable keyboard trap captures desktop HID scancodes and mobile/tablet soft keyboards */}
        <input
          ref={keyTrapRef}
          type="text"
          readOnly
          aria-label="Remote desktop keyboard input capture"
          onKeyDown={(e) => handleKey(e, true)}
          onKeyUp={(e) => handleKey(e, false)}
          className="sr-only"
        />
        <video
          ref={videoRef}
          autoPlay
          playsInline
          muted={excludeMeetAudio}
          className={`h-full w-full ${fitMode === 'fit' ? 'object-contain' : 'object-none'} ${
            hasRemoteVideo ? 'block' : 'hidden'
          }`}
        />

        {!hasRemoteVideo && (
          <div className="pointer-events-none flex flex-col items-center p-8 text-center">
            <div className="rounded-2xl border border-slate-800 bg-slate-900/90 p-4">
              <Monitor
                className={`h-10 w-10 ${isConnected ? 'text-emerald-400' : 'text-sky-400'}`}
              />
            </div>
            <h3 className="mt-4 text-base font-semibold text-slate-100">
              {isConnected
                ? 'WebRTC Transport Connected — Interactive HID Surface Ready'
                : 'Connect WebRTC to Negotiate Screen Track & 5 SCTP DataChannels'}
            </h3>
            <p className="mt-1.5 max-w-lg text-xs text-slate-400">
              Move the cursor, click, or type inside this viewport to send normalized{' '}
              <span className="font-mono text-sky-300">[0.0, 1.0]</span> pointer events and USB HID
              scancodes over the <span className="font-mono text-sky-300">input</span> DataChannel
              directly to <span className="font-mono text-emerald-300">PermissionGuard</span>.
            </p>
            <div className="mt-4 flex flex-wrap justify-center gap-1.5 text-[11px]">
              {DATA_CHANNEL_LABELS.map((ch) => {
                const open = snap.openChannels.includes(ch);
                return (
                  <span
                    key={ch}
                    className={`rounded-md border px-2 py-0.5 font-mono ${
                      open
                        ? 'border-emerald-500/40 bg-emerald-500/15 text-emerald-300'
                        : 'border-slate-800 bg-slate-950 text-slate-500'
                    }`}
                  >
                    {ch}
                  </span>
                );
              })}
            </div>
          </div>
        )}

        {/* Live Telemetry Corner Overlay */}
        <div className="pointer-events-none absolute right-3 bottom-3 flex items-center gap-3 rounded-lg border border-slate-800/90 bg-slate-950/85 px-3 py-1.5 font-mono text-[11px] text-slate-300 backdrop-blur">
          <span>
            Cursor:{' '}
            {cursorCoords ? `${cursorCoords.x.toFixed(3)}, ${cursorCoords.y.toFixed(3)}` : '—, —'}
          </span>
          <span>Sent: {inputSentCount}</span>
          {snap.inputDeniedCount > 0 && (
            <span className="text-amber-300">Blocked (View-Only): {snap.inputDeniedCount}</span>
          )}
        </div>
      </div>

      {/* OS-Aware Virtual Modifier & Quick Key Strip */}
      <div className="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-slate-800/80 bg-slate-900/60 px-4 py-2.5 text-xs">
        <div className="flex flex-wrap items-center gap-2">
          <span className="inline-flex items-center gap-1.5 text-slate-400">
            <Keyboard className="h-3.5 w-3.5 text-sky-400" />
            Sticky Modifiers:
          </span>
          {MODIFIER_KEYS.map((m) => {
            const active = stickyMods.includes(m.id);
            return (
              <button
                key={m.id}
                type="button"
                onClick={() =>
                  setStickyMods((curr) =>
                    curr.includes(m.id) ? curr.filter((x) => x !== m.id) : [...curr, m.id],
                  )
                }
                className={`rounded-lg border px-2.5 py-1 font-mono text-[11px] transition ${
                  active
                    ? 'border-sky-400 bg-sky-500/20 text-sky-200'
                    : 'border-slate-800 bg-slate-950 text-slate-400 hover:border-slate-700'
                }`}
              >
                {m.label}
              </button>
            );
          })}
        </div>

        <div className="flex flex-wrap items-center gap-1.5">
          {(['Escape', 'Tab', 'Enter', 'Backspace'] as const).map((code) => (
            <button
              key={code}
              type="button"
              disabled={!isConnected}
              onClick={() => handleQuickKey(code)}
              className="rounded-lg border border-slate-800 bg-slate-950 px-2.5 py-1 font-mono text-[11px] text-slate-300 transition hover:border-slate-700 disabled:opacity-40"
            >
              {code}
            </button>
          ))}
          <button
            type="button"
            disabled={!isConnected}
            onClick={() => {
              setStickyMods([]);
              sendInputEvent({ kind: 'release_all' });
            }}
            className="rounded-lg border border-amber-500/30 bg-amber-500/10 px-2.5 py-1 font-mono text-[11px] text-amber-200 transition hover:bg-amber-500/20 disabled:opacity-40"
          >
            Release All
          </button>
        </div>
      </div>
    </section>
  );
}
