import { type RefObject, useCallback, useEffect, useRef, useState } from 'react';
import {
  FULLSCREEN_EVENTS,
  type FullscreenMode,
  nativeFullscreenElement,
  toggleFullscreen,
} from '../../../lib/fullscreen';

export interface StageFullscreen {
  /** The stage fills the screen (browser fullscreen) or the window (immersive). */
  active: boolean;
  /** The stage covers the window through CSS because the browser has no fullscreen. */
  immersive: boolean;
  toggle: () => void;
}

/**
 * One fullscreen state for the session stage, shared by the dock button and
 * the keyboard shortcut. Follows the browser when the user leaves fullscreen
 * another way (Escape, the system gesture).
 */
export function useStageFullscreen(stageRef: RefObject<HTMLElement | null>): StageFullscreen {
  const [mode, setMode] = useState<FullscreenMode>('off');
  const modeRef = useRef<FullscreenMode>('off');
  const busyRef = useRef(false);

  const apply = useCallback((next: FullscreenMode) => {
    modeRef.current = next;
    setMode(next);
  }, []);

  useEffect(() => {
    const sync = () => {
      const native = Boolean(nativeFullscreenElement(document));
      if (native) apply('native');
      else if (modeRef.current === 'native') apply('off');
    };
    for (const name of FULLSCREEN_EVENTS) document.addEventListener(name, sync);
    sync();
    return () => {
      for (const name of FULLSCREEN_EVENTS) document.removeEventListener(name, sync);
    };
  }, [apply]);

  // Escape leaves immersive mode the way it leaves browser fullscreen. While
  // remote keyboard capture is on, Escape belongs to the remote computer and
  // never reaches this listener (capture stops it first).
  useEffect(() => {
    if (mode !== 'immersive') return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape' && !event.defaultPrevented) apply('off');
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [mode, apply]);

  const toggle = useCallback(() => {
    if (busyRef.current) return;
    busyRef.current = true;
    void toggleFullscreen(modeRef.current, stageRef.current, document)
      .then(apply)
      .finally(() => {
        busyRef.current = false;
      });
  }, [apply, stageRef]);

  return { active: mode !== 'off', immersive: mode === 'immersive', toggle };
}
