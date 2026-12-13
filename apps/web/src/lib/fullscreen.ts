/**
 * Fullscreen for the session stage.
 *
 * The standard Fullscreen API is missing in some of the places TailAssist
 * runs: an embedded WebKit view that has not enabled it, and Safari on the
 * iPhone, which has no element fullscreen at all. There the stage is made
 * "immersive" instead: it covers the whole window through CSS. Either way
 * the button does something, and one state says whether the stage is large.
 */

type FullscreenDoc = {
  fullscreenElement?: Element | null;
  webkitFullscreenElement?: Element | null;
  exitFullscreen?: () => Promise<void> | void;
  webkitExitFullscreen?: () => Promise<void> | void;
};

type FullscreenTarget = {
  requestFullscreen?: (options?: FullscreenOptions) => Promise<void> | void;
  webkitRequestFullscreen?: () => Promise<void> | void;
};

export type FullscreenMode = 'native' | 'immersive' | 'off';

export const FULLSCREEN_EVENTS = ['fullscreenchange', 'webkitfullscreenchange'] as const;

/** The element the browser currently shows fullscreen, if any. */
export function nativeFullscreenElement(doc: FullscreenDoc): Element | null {
  return doc.fullscreenElement ?? doc.webkitFullscreenElement ?? null;
}

/** Whether this element can ask the browser for fullscreen at all. */
export function canRequestNativeFullscreen(target: FullscreenTarget | null | undefined): boolean {
  if (!target) return false;
  return (
    typeof target.requestFullscreen === 'function' ||
    typeof target.webkitRequestFullscreen === 'function'
  );
}

/**
 * Asks the browser to show the element fullscreen. Resolves false when the
 * API is missing or the browser refuses, so the caller can fall back.
 */
export async function requestNativeFullscreen(
  target: FullscreenTarget | null | undefined,
): Promise<boolean> {
  if (!target) return false;
  try {
    if (typeof target.requestFullscreen === 'function') {
      await target.requestFullscreen({ navigationUI: 'hide' });
      return true;
    }
    if (typeof target.webkitRequestFullscreen === 'function') {
      await target.webkitRequestFullscreen();
      return true;
    }
  } catch {
    // Refused: no user gesture, a permissions policy, or an embedder that
    // exposes the method without allowing it.
  }
  return false;
}

/** Leaves browser fullscreen. Resolves false when there was nothing to leave. */
export async function exitNativeFullscreen(doc: FullscreenDoc): Promise<boolean> {
  if (!nativeFullscreenElement(doc)) return false;
  try {
    if (typeof doc.exitFullscreen === 'function') {
      await doc.exitFullscreen();
      return true;
    }
    if (typeof doc.webkitExitFullscreen === 'function') {
      await doc.webkitExitFullscreen();
      return true;
    }
  } catch {
    // Already left, for example with the Escape key.
  }
  return false;
}

/**
 * Decides what a press of the fullscreen control does next.
 * - anything on  -> off
 * - off          -> native when the browser accepts it, else immersive
 */
export async function toggleFullscreen(
  current: FullscreenMode,
  target: FullscreenTarget | null | undefined,
  doc: FullscreenDoc,
): Promise<FullscreenMode> {
  if (current === 'native' || nativeFullscreenElement(doc)) {
    await exitNativeFullscreen(doc);
    return 'off';
  }
  if (current === 'immersive') return 'off';
  if (await requestNativeFullscreen(target)) return 'native';
  return target ? 'immersive' : 'off';
}
