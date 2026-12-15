import type { InputEvent } from '@tailassist/protocol';
import { type RefObject, useEffect, useLayoutEffect, useRef, useState } from 'react';
import { api } from '../../../lib/api';
import { type MacControlLimit, macControlLimit } from '../../../lib/hostServices';
import { isEditableKeyboardTarget } from '../sessionHelpers';
import { type SystemSignIn, systemSignIn, watchSignInFrames } from './systemSignIn';

const HOST_LOCK_POLL_MS = 3000;

interface HostInputState {
  mac?: MacControlLimit;
  system?: SystemSignIn;
  verified: boolean;
}

export function useViewerHostLock(
  roomId: string,
  participantId: string,
  token: string,
  videoRef: RefObject<HTMLVideoElement | null>,
  visibleStream: MediaStream | null,
  verifyOnConnect: boolean,
) {
  const [hostInput, setHostInput] = useState<HostInputState>();
  const [hasFrame, setHasFrame] = useState(false);
  const frames = useRef<ReturnType<typeof watchSignInFrames> | null>(null);
  const verifiedUntil = useRef(0);

  useEffect(() => {
    setHostInput(undefined);
    verifiedUntil.current = 0;
    if (!roomId) return;
    let cancelled = false;
    // Polls can overlap on a slow link. Only the newest answer counts.
    let sent = 0;
    let applied = 0;
    let expiry: number | undefined;
    const unavailable = () => {
      verifiedUntil.current = 0;
      setHostInput((prev) => ({
        verified: false,
        system: verifyOnConnect || prev?.system ? 'unavailable' : undefined,
      }));
    };
    const poll = () => {
      const id = ++sent;
      const started = performance.now();
      void api
        .getRoomInputStatus({ roomId, participantId, token })
        .then((h) => {
          if (cancelled || id < applied) return;
          applied = id;
          window.clearTimeout(expiry);
          verifiedUntil.current = started + 2 * HOST_LOCK_POLL_MS;
          const remaining = verifiedUntil.current - performance.now();
          if (remaining <= 0 || !h.input_backend) return unavailable();
          setHostInput((prev) => {
            const mac = macControlLimit(h.input_backend, h.input_ready);
            const system = systemSignIn(h.input_backend, h.input_ready, prev?.system);
            return prev?.verified && mac === prev.mac && system === prev.system
              ? prev
              : { mac, system, verified: true };
          });
          expiry = window.setTimeout(unavailable, remaining);
        })
        .catch(() => {
          if (cancelled || id < applied) return;
          applied = id;
          unavailable();
        });
    };
    poll();
    const timer = window.setInterval(poll, HOST_LOCK_POLL_MS);
    return () => {
      cancelled = true;
      window.clearInterval(timer);
      window.clearTimeout(expiry);
    };
  }, [roomId, participantId, token, verifyOnConnect]);

  const system = roomId ? hostInput?.system : undefined;
  const checking = Boolean(roomId && verifyOnConnect && !hostInput);
  useLayoutEffect(() => {
    setHasFrame(false);
    const video = videoRef.current;
    if (!roomId || system !== 'ready' || !video || !visibleStream) return;
    const watch = watchSignInFrames(video, visibleStream, setHasFrame);
    frames.current = watch;
    return () => {
      watch.stop();
      frames.current = null;
    };
  }, [system, roomId, videoRef, visibleStream]);

  const signIn = system === 'ready' && !hasFrame ? 'waiting' : system;
  const limit = !roomId
    ? undefined
    : signIn
      ? signIn === 'ready'
        ? 'unlock'
        : 'unavailable'
      : hostInput?.mac;

  // Re-check on dispatch. Background tabs can delay both health and video timers.
  const allowInput = (kind: InputEvent['kind']) =>
    !checking &&
    (!system ||
      (signIn === 'ready' &&
        kind !== 'type_text' &&
        performance.now() < verifiedUntil.current &&
        frames.current?.fresh() === true));

  // Keep sign-in keystrokes out of a previously focused chat field or dialog.
  // The touch keyboard forwards and clears input immediately.
  useLayoutEffect(() => {
    if (limit !== 'unlock' && !signIn) return;
    const active = document.activeElement;
    if (
      active instanceof HTMLElement &&
      isEditableKeyboardTarget(active) &&
      active.dataset.touchUi !== 'true'
    ) {
      active.blur();
    }
  }, [limit, signIn]);

  return {
    limit,
    signIn,
    allowInput,
    signInPaused: checking || Boolean(signIn && signIn !== 'ready'),
    canSaveFrame: Boolean(roomId && hostInput?.verified && !limit),
  };
}
