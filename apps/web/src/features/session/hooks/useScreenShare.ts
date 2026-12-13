import type { CaptureStatusResponse, Room } from '@tailassist/protocol';
import {
  type Dispatch,
  type MutableRefObject,
  type RefObject,
  type SetStateAction,
  useCallback,
  useEffect,
  useRef,
  useState,
} from 'react';
import { api, type LocalShareStatusResponse } from '../../../lib/api';
import { localShareDisplay } from '../../../lib/displays';
import { getApiBasePath } from '../../../lib/remoteTarget';
import {
  type HostScreenShareState,
  PEER_SCREEN_PUBLISHER_PREFIX,
  TailAssistHostSharer,
  type TailAssistWebRTC,
} from '../../../lib/webrtc';
import type { ControlRequest } from '../sessionHelpers';

export interface UseScreenShareOptions {
  isHost: boolean;
  hostRoom: Room | null;
  viewerRoomId: string;
  viewerParticipantId: string;
  viewerToken: string;
  inputReady: boolean;
  autoStartShare: boolean;
  onAutoShareHandled?: () => void;
  hostMeetRef: RefObject<TailAssistWebRTC | null>;
  rtcRef: RefObject<TailAssistWebRTC | null>;
  hostVideoRef: RefObject<HTMLVideoElement | null>;
  localInputWsRef: MutableRefObject<WebSocket | null>;
  isPeerSharingLocalRef: MutableRefObject<boolean>;
  setNotice: Dispatch<SetStateAction<string | null>>;
  setControlRequests: Dispatch<SetStateAction<ControlRequest[]>>;
}

/**
 * Manages bidirectional local screen sharing for both Host (Native OS Capture
 * with browser getDisplayMedia fallback) and Joined Desktop/Browser Members
 * (/api/local/share/start with browser getDisplayMedia fallback).
 */
export function useScreenShare({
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
}: UseScreenShareOptions) {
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
  const sharerRef = useRef<TailAssistHostSharer | null>(null);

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
  }, [hostRoom?.id, hostRoom?.token, inputReady, hostMeetRef, setNotice]);

  const startHostScreenShare = useCallback(async () => {
    if (!hostRoom?.token || nativeStarting) return;
    setNotice(null);
    setNativeStarting(true);
    let macDesktop = false;
    try {
      const status = await api.getCaptureStatus();
      macDesktop = status.display_server === 'quartz';
      setNativeCapture(status);
      if (status.streaming) {
        hostMeetRef.current?.announceScreenShare(true, inputReady);
        return;
      }
      if (
        macDesktop &&
        (!status.capture_ready || !status.displays.some((d) => d.id === status.active_display_id))
      ) {
        setNotice(status.permissions_hint || 'Select an available display before sharing.');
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
      if (macDesktop || typeof navigator.mediaDevices?.getDisplayMedia !== 'function') {
        setNotice(err instanceof Error ? err.message : 'Unable to start screen capture');
        return;
      }
    } finally {
      setNativeStarting(false);
    }
    if (!macDesktop && typeof navigator.mediaDevices?.getDisplayMedia === 'function') {
      await startHostBrowserShare();
    } else if (macDesktop) {
      setNotice('The selected Mac display is unavailable. Check the display before sharing.');
    }
  }, [hostRoom?.token, nativeStarting, startHostBrowserShare, inputReady, hostMeetRef, setNotice]);

  const stopHostScreenShare = useCallback(
    (announce = true) => {
      sharerRef.current?.stop();
      sharerRef.current = null;
      void api
        .stopCapture()
        .then((next) => setNativeCapture(next))
        .catch(() => {});
      if (announce) {
        hostMeetRef.current?.announceScreenShare(false, false);
      }
    },
    [hostMeetRef],
  );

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
  }, [viewerRoomId, viewerParticipantId, viewerToken, rtcRef, setNotice]);

  const startPeerScreenShare = useCallback(async () => {
    if (!viewerRoomId || !viewerParticipantId || !viewerToken || peerShareStarting) return;
    setNotice(null);
    setPeerShareStarting(true);
    let macDesktop = localDaemonStatus?.display_server === 'quartz';
    try {
      let localStatus = localDaemonStatus;
      if (!localStatus || macDesktop) {
        try {
          localStatus = await api.getLocalShareStatus();
          macDesktop = localStatus.display_server === 'quartz';
          setLocalDaemonStatus(localStatus);
        } catch (err) {
          if (macDesktop) throw err;
          localStatus = null;
        }
      }
      const displayId = localStatus && localShareDisplay(localStatus);
      if (macDesktop && (!localStatus?.capture_ready || !displayId)) {
        setNotice('Select an available Mac display before sharing.');
        return;
      }
      if (localStatus?.capture_ready && displayId) {
        peerSharerRef.current?.stop();
        peerSharerRef.current = null;
        const started = await api.startLocalShare({
          proxy_prefix: getApiBasePath(),
          room_id: viewerRoomId,
          participant_id: viewerParticipantId,
          token: viewerToken,
          display_id: displayId,
          target_fps: 60,
          audio_enabled: true,
        });
        setLocalDaemonStatus(started);
        if (started.active) {
          rtcRef.current?.announceScreenShare(true, Boolean(started.input_ready));
          return;
        }
        if (macDesktop) {
          setNotice(started.error || 'The selected Mac display is unavailable.');
          return;
        }
      }
    } catch (err) {
      if (macDesktop || typeof navigator.mediaDevices?.getDisplayMedia !== 'function') {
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
    rtcRef,
    setNotice,
  ]);

  const stopPeerScreenShare = useCallback(
    (announce = true) => {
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
    },
    [localInputWsRef, rtcRef, setControlRequests],
  );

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
  }, [isHost, isPeerSharingLocalRef]);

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
  }, [localInputWsRef, isPeerSharingLocalRef]);

  const localSharePreviewStream = isHost ? hostPreviewStream : peerPreviewStream;
  useEffect(() => {
    const el = hostVideoRef.current;
    if (!el) return;
    el.srcObject = localSharePreviewStream;
    if (localSharePreviewStream) {
      void el.play().catch(() => {});
    }
  }, [localSharePreviewStream, hostVideoRef]);

  const shareStarting = isHost ? nativeStarting : peerShareStarting;

  return {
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
  };
}
