// The native controller remains authoritative. A locked host can be ready
// before the viewer has actually received a picture of its sign-in screen.
export type SystemSignIn = 'ready' | 'waiting' | 'unavailable';

export function systemSignIn(
  backend?: string,
  ready?: boolean,
  previous?: SystemSignIn,
): SystemSignIn | undefined {
  switch (backend) {
    case 'linux-locked-full':
    case 'windows-locked-full':
      return ready ? 'ready' : 'waiting';
    case 'linux-control-unavailable':
    case 'windows-control-unavailable':
      return 'unavailable';
    case 'linux-uinput':
    case 'windows-sendinput':
      return undefined;
    default:
      // Once locked, only a confirmed return to the desktop clears the gate.
      return previous ? 'unavailable' : undefined;
  }
}

const FRAME_TIMEOUT_MS = 2_000;

// No frame data is read or copied. A playing MediaStream and a nonzero video
// size can both survive a suspended screencast, so require a new presentation.
export function watchSignInFrames(
  video: HTMLVideoElement,
  stream: MediaStream,
  changed: (live: boolean) => void,
) {
  const view = video.ownerDocument.defaultView ?? window;
  const useCallbacks = typeof video.requestVideoFrameCallback === 'function';
  let since = view.performance.now();
  let lastFrame = -Infinity;
  let track: MediaStreamTrack | undefined;
  let live = false;
  let callback: number | undefined;
  let stopped = false;
  const currentTrack = () => {
    if (
      video.ownerDocument.hidden ||
      video.srcObject !== stream ||
      video.paused ||
      video.readyState < video.HAVE_CURRENT_DATA ||
      !video.videoWidth
    )
      return undefined;
    const current = stream.getVideoTracks()[0];
    return current?.readyState === 'live' && !current.muted && current.enabled
      ? current
      : undefined;
  };
  function fresh() {
    return (
      !stopped &&
      !!track &&
      track === currentTrack() &&
      view.performance.now() - lastFrame < FRAME_TIMEOUT_MS
    );
  }
  function check() {
    const next = fresh();
    if (next === live) return;
    live = next;
    changed(live);
  }
  function reset() {
    track = undefined;
    since = view.performance.now();
    if (!useCallbacks) previous = count();
    check();
  }
  function presented(time: number) {
    if (stopped) return;
    track = currentTrack();
    lastFrame = time;
    check();
  }
  function watch() {
    callback = video.requestVideoFrameCallback((_, metadata) => {
      if (stopped) return;
      if (metadata.presentationTime >= since) presented(metadata.presentationTime);
      watch();
    });
  }
  if (useCallbacks) watch();
  // Older WebViews can count displayed frames even without a frame callback.
  function count() {
    const quality = video.getVideoPlaybackQuality?.();
    return quality ? quality.totalVideoFrames - quality.droppedVideoFrames : 0;
  }
  let previous = useCallbacks ? 0 : count();
  const timer = view.setInterval(() => {
    if (!useCallbacks) {
      const value = count();
      if (value > previous) presented(view.performance.now());
      previous = value;
    }
    check();
  }, 250);
  video.ownerDocument.addEventListener('visibilitychange', reset);
  return {
    fresh,
    stop() {
      stopped = true;
      view.clearInterval(timer);
      if (callback !== undefined) video.cancelVideoFrameCallback(callback);
      video.ownerDocument.removeEventListener('visibilitychange', reset);
    },
  };
}
