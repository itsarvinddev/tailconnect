/**
 * Fullscreen for the session stage.
 *
 * The standard Fullscreen API is missing in some of the places TailConnect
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

export interface WindowGeometry {
  innerWidth: number;
  innerHeight: number;
  screen: { width: number; height: number };
  /** `matchMedia('(display-mode: fullscreen)').matches`. */
  displayModeFullscreen?: boolean;
}

/**
 * True when the window itself already covers the whole screen: the macOS
 * green-button full screen, Windows F11 or a kiosk window. Element fullscreen
 * on top of that opens a second fullscreen layer (a new Space on the Mac) and
 * leaving it can drop the window out of its own full screen, so the stage
 * uses immersive mode there instead. A maximized window does not count: the
 * taskbar, dock or title bar keeps it smaller than the screen.
 */
export function windowFillsScreen(geo: WindowGeometry | null | undefined): boolean {
  if (!geo) return false;
  if (geo.displayModeFullscreen) return true;
  const { width, height } = geo.screen ?? { width: 0, height: 0 };
  if (!(width > 0 && height > 0)) return false;
  return Math.abs(geo.innerWidth - width) <= 1 && Math.abs(geo.innerHeight - height) <= 1;
}

/** Reads the current window's geometry for windowFillsScreen. */
export function currentWindowGeometry(): WindowGeometry | null {
  if (typeof window === 'undefined') return null;
  let displayModeFullscreen = false;
  try {
    displayModeFullscreen = window.matchMedia?.('(display-mode: fullscreen)').matches === true;
  } catch {
    displayModeFullscreen = false;
  }
  return {
    innerWidth: window.innerWidth,
    innerHeight: window.innerHeight,
    screen: { width: window.screen?.width ?? 0, height: window.screen?.height ?? 0 },
    displayModeFullscreen,
  };
}

/**
 * Decides what a press of the fullscreen control does next.
 * - anything on  -> off
 * - off          -> immersive when the window already fills the screen,
 *                   else native when the browser accepts it, else immersive
 */
export async function toggleFullscreen(
  current: FullscreenMode,
  target: FullscreenTarget | null | undefined,
  doc: FullscreenDoc,
  opts: { windowFillsScreen?: boolean } = {},
): Promise<FullscreenMode> {
  if (current === 'native' || nativeFullscreenElement(doc)) {
    await exitNativeFullscreen(doc);
    return 'off';
  }
  if (current === 'immersive') return 'off';
  if (!target) return 'off';
  if (opts.windowFillsScreen) return 'immersive';
  if (await requestNativeFullscreen(target)) return 'native';
  return 'immersive';
}
