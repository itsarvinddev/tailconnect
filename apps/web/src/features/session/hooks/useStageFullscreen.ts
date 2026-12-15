import { type RefObject, useCallback, useEffect, useRef, useState } from 'react';
import {
  currentWindowGeometry,
  exitNativeFullscreen,
  FULLSCREEN_EVENTS,
  type FullscreenMode,
  nativeFullscreenElement,
  toggleFullscreen,
  windowFillsScreen,
} from '../../../lib/fullscreen';

function macWindow(action: 'state' | 'toggleFullscreen') {
  const handler = (
    window as Window & {
      webkit?: {
        messageHandlers?: {
          tailassistWindow?: { postMessage: (message: { action: string }) => void };
        };
      };
    }
  ).webkit?.messageHandlers?.tailassistWindow;
  if (!handler) return false;
  try {
    handler.postMessage({ action });
    return true;
  } catch {
    return false;
  }
}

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
    const macState = (event: Event) => {
      if (event instanceof CustomEvent && typeof event.detail === 'boolean')
        apply(event.detail ? 'immersive' : 'off');
    };
    window.addEventListener('tailassist-fullscreen', macState);
    const appKit = macWindow('state');
    // F11 and window-manager fullscreen do not fire fullscreenchange. Track
    // their transitions separately so the dock can still turn immersive mode
    // off without requesting (or undoing) a second layer of fullscreen.
    let windowFullscreen = false;
    const displayMode = window.matchMedia?.('(display-mode: fullscreen)');
    const syncWindow = () => {
      if (
        appKit ||
        busyRef.current ||
        nativeFullscreenElement(document) ||
        modeRef.current === 'native'
      )
        return;
      const fills = windowFillsScreen(currentWindowGeometry());
      if (windowFullscreen === fills) return;
      windowFullscreen = fills;
      apply(fills ? 'immersive' : 'off');
    };
    window.addEventListener('resize', syncWindow);
    displayMode?.addEventListener?.('change', syncWindow);
    const sync = () => {
      const native = Boolean(nativeFullscreenElement(document));
      if (native) apply('native');
      else if (modeRef.current === 'native') apply('off');
    };
    for (const name of FULLSCREEN_EVENTS) document.addEventListener(name, sync);
    sync();
    syncWindow();
    return () => {
      window.removeEventListener('resize', syncWindow);
      displayMode?.removeEventListener?.('change', syncWindow);
      window.removeEventListener('tailassist-fullscreen', macState);
      for (const name of FULLSCREEN_EVENTS) document.removeEventListener(name, sync);
    };
  }, [apply]);

  // Escape leaves immersive mode the way it leaves browser fullscreen. While
  // remote keyboard capture is on, Escape belongs to the remote computer and
  // never reaches this listener (capture stops it first).
  useEffect(() => {
    if (mode !== 'immersive') return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.target instanceof Element && event.target.closest('dialog')) return;
      if (event.key === 'Escape' && !event.defaultPrevented && !macWindow('toggleFullscreen'))
        apply('off');
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [mode, apply]);

  // Leaving the session (or closing its window) leaves the stage fullscreen
  // too, so the dashboard never comes back stuck in browser fullscreen.
  useEffect(
    () => () => {
      if (modeRef.current === 'native') void exitNativeFullscreen(document);
    },
    [],
  );

  const toggle = useCallback(() => {
    if (busyRef.current) return;
    if (!nativeFullscreenElement(document) && macWindow('toggleFullscreen')) return;
    busyRef.current = true;
    void toggleFullscreen(modeRef.current, stageRef.current, document, {
      windowFillsScreen: windowFillsScreen(currentWindowGeometry()),
    })
      .then(apply)
      .finally(() => {
        busyRef.current = false;
      });
  }, [apply, stageRef]);

  return { active: mode !== 'off', immersive: mode === 'immersive', toggle };
}
