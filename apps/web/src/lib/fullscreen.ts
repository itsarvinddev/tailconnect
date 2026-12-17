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

export function nativeFullscreenElement(doc: FullscreenDoc): Element | null {
  return doc.fullscreenElement ?? doc.webkitFullscreenElement ?? null;
}

export function canRequestNativeFullscreen(target: FullscreenTarget | null | undefined): boolean {
  if (!target) return false;
  return (
    typeof target.requestFullscreen === 'function' ||
    typeof target.webkitRequestFullscreen === 'function'
  );
}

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
  } catch {}
  return false;
}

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
  } catch {}
  return false;
}

export interface WindowGeometry {
  innerWidth: number;
  innerHeight: number;
  screen: { width: number; height: number };
  displayModeFullscreen?: boolean;
}

export function windowFillsScreen(geo: WindowGeometry | null | undefined): boolean {
  if (!geo) return false;
  if (geo.displayModeFullscreen) return true;
  const { width, height } = geo.screen ?? { width: 0, height: 0 };
  if (!(width > 0 && height > 0)) return false;
  return Math.abs(geo.innerWidth - width) <= 1 && Math.abs(geo.innerHeight - height) <= 1;
}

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
  // On macOS, DOM element fullscreen inside an already fullscreen window creates a nested Space whose exit can also exit window fullscreen.
  if (opts.windowFillsScreen) return 'immersive';
  if (await requestNativeFullscreen(target)) return 'native';
  return 'immersive';
}
