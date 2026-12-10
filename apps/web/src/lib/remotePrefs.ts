import type { PreferredVideoCodec } from '@tailassist/protocol';

const SHOW_HOST_CURSOR_KEY = 'tailassist.remote.showHostCursor';
const MAP_CROSS_OS_MODS_KEY = 'tailassist.remote.mapCrossOSModifiers';
const NATIVE_RESOLUTION_KEY = 'tailassist.stream.nativeResolution';
const PREFERRED_CODEC_KEY = 'tailassist.stream.preferredCodec';
const HDR_ENABLED_KEY = 'tailassist.stream.hdrEnabled';
const REMOTE_PREFS_EVENT = 'tailassist:remote-prefs';

export interface RemoteControlPrefs {
  /** Show the controlled computer's main OS cursor inside the video stream while controlling (default false). */
  showHostCursor: boolean;
  /** Map Ctrl <-> Cmd shortcuts automatically when viewer OS and remote OS differ between macOS and Linux/Windows (default true). */
  mapCrossOSModifiers: boolean;
  /** Stream up to native display resolution (up to 4K / 3440x1440 ultrawide) in High & Ultra modes (default true). */
  nativeResolution: boolean;
  /** Preferred video codec: auto (HEVC when both endpoints support it, else H.264 High), h265, or h264 (default 'auto'). */
  preferredCodec: PreferredVideoCodec;
  /** Request 10-bit HEVC Main10 BT.2020 PQ HDR when both host & viewer display support HDR (default false; auto HDR->SDR tone-mapping when off). */
  hdrEnabled: boolean;
}

export function loadShowHostCursorPref(): boolean {
  try {
    return window.localStorage.getItem(SHOW_HOST_CURSOR_KEY) === 'true';
  } catch {
    return false;
  }
}

export function loadMapCrossOSModifiersPref(): boolean {
  try {
    const raw = window.localStorage.getItem(MAP_CROSS_OS_MODS_KEY);
    if (raw === null) return true;
    return raw !== 'false';
  } catch {
    return true;
  }
}

export function loadNativeResolutionPref(): boolean {
  try {
    const raw = window.localStorage.getItem(NATIVE_RESOLUTION_KEY);
    if (raw === null) return true;
    return raw !== 'false';
  } catch {
    return true;
  }
}

export function loadPreferredCodecPref(): PreferredVideoCodec {
  try {
    const raw = window.localStorage.getItem(PREFERRED_CODEC_KEY);
    if (raw === 'h265' || raw === 'h264' || raw === 'auto') {
      return raw;
    }
    return 'auto';
  } catch {
    return 'auto';
  }
}

export function loadHDREnabledPref(): boolean {
  try {
    return window.localStorage.getItem(HDR_ENABLED_KEY) === 'true';
  } catch {
    return false;
  }
}

export function loadRemoteControlPrefs(): RemoteControlPrefs {
  return {
    showHostCursor: loadShowHostCursorPref(),
    mapCrossOSModifiers: loadMapCrossOSModifiersPref(),
    nativeResolution: loadNativeResolutionPref(),
    preferredCodec: loadPreferredCodecPref(),
    hdrEnabled: loadHDREnabledPref(),
  };
}

function notifyRemotePrefsChanged(): void {
  try {
    window.dispatchEvent(
      new CustomEvent<RemoteControlPrefs>(REMOTE_PREFS_EVENT, {
        detail: loadRemoteControlPrefs(),
      }),
    );
  } catch {
    // Non-browser test environment without CustomEvent.
  }
}

export function saveShowHostCursorPref(show: boolean): void {
  try {
    window.localStorage.setItem(SHOW_HOST_CURSOR_KEY, show ? 'true' : 'false');
  } catch {
    // Storage unavailable.
  }
  notifyRemotePrefsChanged();
}

export function saveMapCrossOSModifiersPref(enabled: boolean): void {
  try {
    window.localStorage.setItem(MAP_CROSS_OS_MODS_KEY, enabled ? 'true' : 'false');
  } catch {
    // Storage unavailable.
  }
  notifyRemotePrefsChanged();
}

export function saveNativeResolutionPref(enabled: boolean): void {
  try {
    window.localStorage.setItem(NATIVE_RESOLUTION_KEY, enabled ? 'true' : 'false');
  } catch {
    // Storage unavailable.
  }
  notifyRemotePrefsChanged();
}

export function savePreferredCodecPref(codec: PreferredVideoCodec): void {
  try {
    window.localStorage.setItem(PREFERRED_CODEC_KEY, codec);
  } catch {
    // Storage unavailable.
  }
  notifyRemotePrefsChanged();
}

export function saveHDREnabledPref(enabled: boolean): void {
  try {
    window.localStorage.setItem(HDR_ENABLED_KEY, enabled ? 'true' : 'false');
  } catch {
    // Storage unavailable.
  }
  notifyRemotePrefsChanged();
}

export function subscribeRemoteControlPrefs(
  listener: (prefs: RemoteControlPrefs) => void,
): () => void {
  const onCustom = () => listener(loadRemoteControlPrefs());
  const onStorage = (e: StorageEvent) => {
    if (
      e.key === SHOW_HOST_CURSOR_KEY ||
      e.key === MAP_CROSS_OS_MODS_KEY ||
      e.key === NATIVE_RESOLUTION_KEY ||
      e.key === PREFERRED_CODEC_KEY ||
      e.key === HDR_ENABLED_KEY ||
      e.key === null
    ) {
      listener(loadRemoteControlPrefs());
    }
  };
  window.addEventListener(REMOTE_PREFS_EVENT, onCustom);
  window.addEventListener('storage', onStorage);
  return () => {
    window.removeEventListener(REMOTE_PREFS_EVENT, onCustom);
    window.removeEventListener('storage', onStorage);
  };
}
