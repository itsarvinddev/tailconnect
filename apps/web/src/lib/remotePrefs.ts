const SHOW_HOST_CURSOR_KEY = 'tailassist.remote.showHostCursor';
const MAP_CROSS_OS_MODS_KEY = 'tailassist.remote.mapCrossOSModifiers';
const REMOTE_PREFS_EVENT = 'tailassist:remote-prefs';

export interface RemoteControlPrefs {
  /** Show the controlled computer's main OS cursor inside the video stream while controlling (default false). */
  showHostCursor: boolean;
  /** Map Ctrl <-> Cmd shortcuts automatically when viewer OS and remote OS differ between macOS and Linux/Windows (default true). */
  mapCrossOSModifiers: boolean;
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

export function loadRemoteControlPrefs(): RemoteControlPrefs {
  return {
    showHostCursor: loadShowHostCursorPref(),
    mapCrossOSModifiers: loadMapCrossOSModifiersPref(),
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

export function subscribeRemoteControlPrefs(
  listener: (prefs: RemoteControlPrefs) => void,
): () => void {
  const onCustom = () => listener(loadRemoteControlPrefs());
  const onStorage = (e: StorageEvent) => {
    if (e.key === SHOW_HOST_CURSOR_KEY || e.key === MAP_CROSS_OS_MODS_KEY || e.key === null) {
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
