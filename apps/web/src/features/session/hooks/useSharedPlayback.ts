import { type RefObject, useCallback, useEffect, useRef, useState } from 'react';

// Browser autoplay policy rejects unmuted play() with NotAllowedError before a user gesture, so fall back to muted playback and retry unmuted synchronously on click.
export async function playSharedMedia(
  video: HTMLVideoElement,
  muted: boolean,
  current: () => boolean,
) {
  video.muted = muted;
  try {
    await video.play();
  } catch (error) {
    if (!current() || muted || !(error instanceof Error) || error.name !== 'NotAllowedError')
      return false;
    video.muted = true;
    await video.play().catch(() => {});
    return true;
  }
  return false;
}

export function useSharedPlayback(
  ref: RefObject<HTMLVideoElement | null>,
  stream: MediaStream | null,
) {
  const [muted, setMuted] = useState(false);
  const [blocked, setBlocked] = useState(false);
  const choice = useRef(false);
  const attempt = useRef(0);
  const play = useCallback(
    (silent: boolean) => {
      const video = ref.current;
      if (!video || !stream || video.srcObject !== stream) return;
      const id = ++attempt.current;
      const current = () => attempt.current === id && video.srcObject === stream;
      void playSharedMedia(video, silent, current).then((result) => {
        if (current()) setBlocked(result);
      });
    },
    [ref, stream],
  );

  useEffect(() => {
    const video = ref.current;
    if (!video) return;
    setBlocked(false);
    video.srcObject = stream;
    if (!stream) return;
    const start = () => play(choice.current);
    const resume = () => {
      if (video.paused) start();
    };
    start();
    stream.addEventListener('addtrack', resume);
    video.addEventListener('canplay', resume);
    return () => {
      ++attempt.current;
      stream.removeEventListener('addtrack', resume);
      video.removeEventListener('canplay', resume);
    };
  }, [stream, ref, play]);

  const toggle = () => {
    const silent = !(muted || blocked);
    choice.current = silent;
    setMuted(silent);
    play(silent);
  };
  return { audioMuted: muted || blocked, blocked, toggle };
}
