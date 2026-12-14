import { type RefObject, useLayoutEffect, useRef } from 'react';
import { saveLastSeenFrame } from '../../../lib/lastSeen';

interface ScreenState {
  hostName: string;
  viewer: boolean;
  directRemote: boolean;
  sharerId: string;
  sharingLocally: boolean;
  showingScreen: boolean;
  privacy: boolean;
  ready: boolean;
}

export function canSaveLastSeenFrame(state: ScreenState): boolean {
  return (
    Boolean(state.hostName.trim()) &&
    state.viewer &&
    state.directRemote &&
    state.sharerId === 'p_host' &&
    !state.sharingLocally &&
    state.showingScreen &&
    !state.privacy &&
    state.ready
  );
}

interface FrameSource extends ScreenState {
  roomId: string;
  closed: boolean;
  stream: MediaStream | null;
  videoRef: RefObject<HTMLVideoElement | null>;
}

export function useLastSeenFrame(source: FrameSource) {
  const { roomId, videoRef, closed } = source;
  const latest = useRef(source);
  useLayoutEffect(() => {
    latest.current = source;
  }, [source]);

  // Layout cleanup runs before React removes the video and before the RTC
  // effect disconnects. Never save on eligibility changes (e.g. privacy on).
  useLayoutEffect(() => {
    const video = videoRef.current;
    if (!roomId || !video) return;
    const save = () => {
      const state = latest.current;
      if (!canSaveLastSeenFrame(state) || !state.stream || video.srcObject !== state.stream) return;
      const track = state.stream.getVideoTracks()[0];
      if (!track || track.muted || !track.enabled || track.readyState !== 'live') return;
      if (video.hidden || video.paused || video.readyState < video.HAVE_CURRENT_DATA) return;
      void saveLastSeenFrame(state.hostName, video);
    };
    if (closed) return;
    const onVisibility = () => {
      if (document.hidden) save();
    };
    const timer = window.setInterval(save, 60_000);
    document.addEventListener('visibilitychange', onVisibility);
    window.addEventListener('pagehide', save);
    return () => {
      window.clearInterval(timer);
      document.removeEventListener('visibilitychange', onVisibility);
      window.removeEventListener('pagehide', save);
      save();
    };
  }, [roomId, videoRef, closed]);
}
