import { afterEach, describe, expect, test } from 'bun:test';
import { browserKeyToHID, isMacOSName, isModifierHID, remapCrossOSKey } from './hid';
import {
  loadRemoteControlPrefs,
  type RemoteControlPrefs,
  resolveHDREnabled,
  saveDynamicRangePref,
  saveHDREnabledPref,
  saveMapCrossOSModifiersPref,
  saveNativeResolutionPref,
  savePreferredCodecPref,
  saveShowHostCursorPref,
  subscribeRemoteControlPrefs,
} from './remotePrefs';

describe('remotePrefs', () => {
  const origWindow = globalThis.window;

  afterEach(() => {
    if (origWindow === undefined) {
      // @ts-expect-error test cleanup
      delete globalThis.window;
    } else {
      globalThis.window = origWindow;
    }
  });

  function installMockWindow(opts?: { hdrDisplay?: boolean }) {
    const store = new Map<string, string>();
    const listeners = new Map<string, Set<(ev: unknown) => void>>();
    const hdrDisplay = opts?.hdrDisplay ?? false;
    globalThis.window = {
      localStorage: {
        getItem: (k: string) => store.get(k) ?? null,
        setItem: (k: string, v: string) => store.set(k, v),
      },
      matchMedia: (query: string) => ({
        matches: query === '(dynamic-range: high)' ? hdrDisplay : false,
      }),
      addEventListener: (type: string, fn: (ev: unknown) => void) => {
        if (!listeners.has(type)) listeners.set(type, new Set());
        listeners.get(type)?.add(fn);
      },
      removeEventListener: (type: string, fn: (ev: unknown) => void) => {
        listeners.get(type)?.delete(fn);
      },
      dispatchEvent: (ev: { type: string }) => {
        for (const fn of listeners.get(ev.type) ?? []) {
          fn(ev);
        }
        return true;
      },
    } as unknown as Window & typeof globalThis;
    return store;
  }

  test('defaults to host cursor hidden, cross-OS shortcuts on, native resolution on, auto codec, SDR dynamic range', () => {
    installMockWindow();
    expect(loadRemoteControlPrefs()).toEqual({
      showHostCursor: false,
      mapCrossOSModifiers: true,
      nativeResolution: true,
      preferredCodec: 'auto',
      dynamicRange: 'sdr',
      hdrEnabled: false,
    });
  });

  test('persists updates and notifies subscribers live', () => {
    installMockWindow();
    const seen: RemoteControlPrefs[] = [];
    const unsub = subscribeRemoteControlPrefs((prefs) => seen.push(prefs));

    saveShowHostCursorPref(true);
    expect(loadRemoteControlPrefs().showHostCursor).toBe(true);
    expect(seen.at(-1)).toEqual({
      showHostCursor: true,
      mapCrossOSModifiers: true,
      nativeResolution: true,
      preferredCodec: 'auto',
      dynamicRange: 'sdr',
      hdrEnabled: false,
    });

    saveMapCrossOSModifiersPref(false);
    expect(loadRemoteControlPrefs().mapCrossOSModifiers).toBe(false);
    expect(seen.at(-1)).toEqual({
      showHostCursor: true,
      mapCrossOSModifiers: false,
      nativeResolution: true,
      preferredCodec: 'auto',
      dynamicRange: 'sdr',
      hdrEnabled: false,
    });

    saveNativeResolutionPref(false);
    savePreferredCodecPref('h265');
    saveHDREnabledPref(true);
    expect(seen.at(-1)).toEqual({
      showHostCursor: true,
      mapCrossOSModifiers: false,
      nativeResolution: false,
      preferredCodec: 'h265',
      dynamicRange: 'hdr',
      hdrEnabled: true,
    });

    unsub();
  });

  test('maps dynamicRange modes (sdr / auto / hdr) cleanly to hdrEnabled with legacy compatibility', () => {
    expect(resolveHDREnabled('sdr', true)).toBe(false);
    expect(resolveHDREnabled('sdr', false)).toBe(false);
    expect(resolveHDREnabled('hdr', false)).toBe(true);
    expect(resolveHDREnabled('hdr', true)).toBe(true);
    expect(resolveHDREnabled('auto', true)).toBe(true);
    expect(resolveHDREnabled('auto', false)).toBe(false);

    // Legacy storage with only hdrEnabled=true loads as dynamicRange='hdr'
    const sdrStore = installMockWindow({ hdrDisplay: false });
    sdrStore.set('tailassist.stream.hdrEnabled', 'true');
    expect(loadRemoteControlPrefs().dynamicRange).toBe('hdr');
    expect(loadRemoteControlPrefs().hdrEnabled).toBe(true);

    // Auto mode on SDR display resolves hdrEnabled=false
    saveDynamicRangePref('auto');
    expect(loadRemoteControlPrefs().dynamicRange).toBe('auto');
    expect(loadRemoteControlPrefs().hdrEnabled).toBe(false);

    // Auto mode on HDR display resolves hdrEnabled=true
    const hdrStore = installMockWindow({ hdrDisplay: true });
    hdrStore.set('tailassist.stream.dynamicRange', 'auto');
    expect(loadRemoteControlPrefs().dynamicRange).toBe('auto');
    expect(loadRemoteControlPrefs().hdrEnabled).toBe(true);

    // Explicit SDR stays false even on an HDR display
    saveDynamicRangePref('sdr');
    expect(loadRemoteControlPrefs().dynamicRange).toBe('sdr');
    expect(loadRemoteControlPrefs().hdrEnabled).toBe(false);
  });
});

describe('cross-OS HID shortcut remapping', () => {
  test('detects macOS platform identifiers reliably', () => {
    expect(isMacOSName('darwin/arm64')).toBe(true);
    expect(isMacOSName('macOS')).toBe(true);
    expect(isMacOSName('linux/amd64')).toBe(false);
    expect(isMacOSName('windows')).toBe(false);
    expect(isMacOSName(undefined)).toBe(false);
  });

  test('swaps Meta <-> Ctrl keys and modifier flags only when enabled', () => {
    expect(remapCrossOSKey(227, ['meta'], true)).toEqual({ hid: 224, modifiers: ['ctrl'] });
    expect(remapCrossOSKey(224, ['ctrl'], true)).toEqual({ hid: 227, modifiers: ['meta'] });
    expect(remapCrossOSKey(6, ['meta', 'shift'], true)).toEqual({
      hid: 6,
      modifiers: ['ctrl', 'shift'],
    });
    expect(remapCrossOSKey(6, ['ctrl'], true)).toEqual({ hid: 6, modifiers: ['meta'] });
    expect(remapCrossOSKey(6, ['meta'], false)).toEqual({ hid: 6, modifiers: ['meta'] });
  });

  test('identifies modifier HID codes and falls back to e.key when e.code is absent', () => {
    expect(isModifierHID(224)).toBe(true);
    expect(isModifierHID(231)).toBe(true);
    expect(isModifierHID(6)).toBe(false);
    expect(browserKeyToHID('', 'Enter')).toBe(40);
    expect(browserKeyToHID('', 'c')).toBe(6);
    expect(browserKeyToHID('KeyV', 'v')).toBe(25);
  });
});
