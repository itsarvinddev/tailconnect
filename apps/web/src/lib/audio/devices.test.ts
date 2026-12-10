import { afterEach, describe, expect, test } from 'bun:test';
import {
  applyAudioSinkId,
  enumerateMediaDevices,
  loadPreferredDevices,
  savePreferredDevice,
} from './devices';

describe('media device enumeration & preference persistence', () => {
  const origWindow = globalThis.window;
  const origNavigator = globalThis.navigator;

  afterEach(() => {
    if (origWindow === undefined) {
      // @ts-expect-error test cleanup
      delete globalThis.window;
    } else {
      globalThis.window = origWindow;
    }
    if (origNavigator === undefined) {
      // @ts-expect-error test cleanup
      delete globalThis.navigator;
    } else {
      globalThis.navigator = origNavigator;
    }
  });

  test('persists and clears preferred mic, camera, and speaker device IDs', () => {
    const store = new Map<string, string>();
    globalThis.window = {
      localStorage: {
        getItem: (k: string) => store.get(k) ?? null,
        setItem: (k: string, v: string) => store.set(k, v),
        removeItem: (k: string) => store.delete(k),
      },
    } as unknown as Window & typeof globalThis;

    expect(loadPreferredDevices()).toEqual({
      micDeviceId: '',
      camDeviceId: '',
      speakerDeviceId: '',
    });

    savePreferredDevice('mic', 'mic-usb-1');
    savePreferredDevice('cam', 'cam-hd-2');
    savePreferredDevice('speaker', 'spk-bt-3');

    expect(loadPreferredDevices()).toEqual({
      micDeviceId: 'mic-usb-1',
      camDeviceId: 'cam-hd-2',
      speakerDeviceId: 'spk-bt-3',
    });

    savePreferredDevice('mic', '   ');
    expect(loadPreferredDevices().micDeviceId).toBe('');
  });

  test('groups mics, cameras, and speakers with fallback labels when unlabeled', async () => {
    globalThis.navigator = {
      mediaDevices: {
        enumerateDevices: async () => [
          { deviceId: 'm1', kind: 'audioinput', label: 'Shure MV7', groupId: 'g1' },
          { deviceId: 'm2', kind: 'audioinput', label: '', groupId: 'g2' },
          { deviceId: '', kind: 'audioinput', label: 'Ignored Empty ID', groupId: 'g3' },
          { deviceId: 'c1', kind: 'videoinput', label: '', groupId: 'g4' },
          { deviceId: 's1', kind: 'audiooutput', label: 'Studio Headphones', groupId: 'g5' },
        ],
      },
    } as unknown as Navigator;

    const snap = await enumerateMediaDevices();
    expect(snap.mics).toEqual([
      { deviceId: 'm1', label: 'Shure MV7', kind: 'audioinput' },
      { deviceId: 'm2', label: 'Microphone 2', kind: 'audioinput' },
    ]);
    expect(snap.cams).toEqual([{ deviceId: 'c1', label: 'Camera 1', kind: 'videoinput' }]);
    expect(snap.speakers).toEqual([
      { deviceId: 's1', label: 'Studio Headphones', kind: 'audiooutput' },
    ]);
  });

  test('applyAudioSinkId delegates to setSinkId and degrades cleanly when unsupported', async () => {
    const calls: string[] = [];
    const supportedEl = {
      setSinkId: async (id: string) => {
        calls.push(id);
      },
    } as unknown as HTMLMediaElement;

    expect(await applyAudioSinkId(supportedEl, 'spk-1')).toBe(true);
    expect(await applyAudioSinkId(supportedEl, '')).toBe(true);
    expect(calls).toEqual(['spk-1', 'default']);

    const unsupportedEl = {} as unknown as HTMLMediaElement;
    expect(await applyAudioSinkId(unsupportedEl, 'spk-1')).toBe(false);
    expect(await applyAudioSinkId(null, 'spk-1')).toBe(false);
  });
});
