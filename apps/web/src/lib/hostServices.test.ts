import { describe, expect, test } from 'bun:test';
import type { InputEvent } from '@tailassist/protocol';
import {
  activeLockedControl,
  hostServices,
  isMacControlRestricted,
  macControlLimit,
  remoteUnlockSwitchActions,
  remoteUnlockToggleAction,
  type SecureDesktopStatus,
  shouldSendRemoteInput,
  showRemoteUnlockSwitch,
} from './hostServices';

test('a locked Mac can be pointer-only or unavailable, regardless of app permissions', () => {
  for (const backend of ['darwin-locked-pointer', 'darwin-unlock-cgevent']) {
    expect(macControlLimit(backend, true)).toBe('pointer');
    expect(macControlLimit(backend, false)).toBe('unavailable');
    expect(macControlLimit(backend)).toBe('unavailable');
  }
  expect(macControlLimit('darwin-control-unavailable', false)).toBe('unavailable');
  expect(macControlLimit('darwin-hid', true)).toBeUndefined();
  expect(macControlLimit('linux-uinput', false)).toBeUndefined();
});

test('Remote unlock on a locked Mac is full control, and only when input is ready', () => {
  expect(macControlLimit('darwin-locked-full', true)).toBe('unlock');
  expect(macControlLimit('darwin-locked-full', false)).toBe('unavailable');
  expect(macControlLimit('darwin-locked-full')).toBe('unavailable');
  expect(isMacControlRestricted('unlock')).toBe(false);
  expect(isMacControlRestricted('pointer')).toBe(true);
  expect(isMacControlRestricted('unavailable')).toBe(true);
  expect(isMacControlRestricted(undefined)).toBe(false);
});

describe('shouldSendRemoteInput', () => {
  const keyboard: InputEvent['kind'][] = ['key_down', 'key_up', 'type_text'];
  const pointer: InputEvent['kind'][] = [
    'mouse_move',
    'mouse_button',
    'mouse_wheel',
    'release_all',
  ];

  test('sends keys, clicks and scrolling with Remote unlock, as on an unlocked desktop', () => {
    for (const kind of [...keyboard, ...pointer]) {
      expect(shouldSendRemoteInput(kind, 'unlock'), kind).toBe(true);
      expect(shouldSendRemoteInput(kind, undefined), kind).toBe(true);
      expect(shouldSendRemoteInput(kind, null), kind).toBe(true);
    }
  });

  test('withholds key presses and text while the locked Mac is pointer-only or unavailable', () => {
    for (const limit of ['pointer', 'unavailable'] as const) {
      for (const kind of ['key_down', 'type_text'] as const) {
        expect(shouldSendRemoteInput(kind, limit), kind).toBe(false);
      }
      for (const kind of pointer) expect(shouldSendRemoteInput(kind, limit), kind).toBe(true);
    }
  });

  test('never withholds a key release, so a key cannot stay held on the host', () => {
    for (const limit of ['pointer', 'unavailable', 'unlock', undefined, null] as const) {
      expect(shouldSendRemoteInput('key_up', limit)).toBe(true);
    }
  });
});

describe('Remote unlock switch', () => {
  const mac: SecureDesktopStatus = {
    platform: 'darwin',
    supported: true,
    installed: true,
    ready: true,
    active: false,
    approval_required: false,
    remote_unlock_enabled: false,
    locked_control: 'none',
  };

  test('is shown only for a supported Mac whose engine reports the setting', () => {
    expect(showRemoteUnlockSwitch(mac)).toBe(true);
    expect(showRemoteUnlockSwitch({ ...mac, remote_unlock_enabled: true })).toBe(true);
    expect(showRemoteUnlockSwitch({ ...mac, remote_unlock_enabled: undefined })).toBe(false);
    expect(showRemoteUnlockSwitch({ ...mac, supported: false })).toBe(false);
    expect(showRemoteUnlockSwitch({ ...mac, platform: 'windows' })).toBe(false);
    expect(showRemoteUnlockSwitch(null)).toBe(false);
  });

  test('posts the action that flips the current state', () => {
    expect(remoteUnlockSwitchActions({ installed: false, remote_unlock_enabled: false })).toEqual([
      'install',
      'unlock_on',
    ]);
    expect(remoteUnlockSwitchActions({ installed: true, remote_unlock_enabled: false })).toEqual([
      'unlock_on',
    ]);
    expect(remoteUnlockSwitchActions({ installed: false, remote_unlock_enabled: true })).toEqual([
      'unlock_off',
    ]);
    expect(remoteUnlockToggleAction(false)).toBe('unlock_on');
    expect(remoteUnlockToggleAction(true)).toBe('unlock_off');
  });

  test('sends unlock_on and unlock_off to the secure desktop endpoint', async () => {
    const originalFetch = globalThis.fetch;
    const calls: Array<{ url: string; body: unknown }> = [];
    try {
      Object.defineProperty(globalThis, 'fetch', {
        configurable: true,
        writable: true,
        value: (url: string, init?: RequestInit) => {
          const body = JSON.parse(String(init?.body)) as { action: string };
          calls.push({ url, body });
          return Promise.resolve(
            Response.json({ ...mac, remote_unlock_enabled: body.action === 'unlock_on' }),
          );
        },
      });
      const on = await hostServices.configureSecureDesktop('unlock_on');
      expect(on.remote_unlock_enabled).toBe(true);
      const off = await hostServices.configureSecureDesktop('unlock_off');
      expect(off.remote_unlock_enabled).toBe(false);
      expect(calls).toEqual([
        { url: '/api/system/secure-desktop', body: { action: 'unlock_on' } },
        { url: '/api/system/secure-desktop', body: { action: 'unlock_off' } },
      ]);
    } finally {
      globalThis.fetch = originalFetch;
    }
  });

  test('reports the active locked lease, falling back to the older pointer flag', () => {
    expect(activeLockedControl({ ...mac, locked_control: 'full' })).toBe('full');
    expect(activeLockedControl({ ...mac, locked_control: 'pointer' })).toBe('pointer');
    expect(activeLockedControl({ ...mac, locked_control: 'none' })).toBe('none');
    expect(
      activeLockedControl({ ...mac, locked_control: undefined, locked_pointer_only: true }),
    ).toBe('pointer');
    expect(activeLockedControl({ ...mac, locked_control: undefined })).toBe('none');
  });
});

describe('hostServices request error handling', () => {
  test('produces clean HTTP status errors on non-JSON proxy error responses', async () => {
    const originalFetch = globalThis.fetch;
    try {
      Object.defineProperty(globalThis, 'fetch', {
        configurable: true,
        writable: true,
        value: () =>
          Promise.resolve(
            new Response('<html>502 Bad Gateway</html>', {
              status: 502,
              headers: { 'Content-Type': 'text/html' },
            }),
          ),
      });
      await expect(hostServices.secureStatus()).rejects.toThrow('HTTP 502');
      await expect(hostServices.updateStatus()).rejects.toThrow('HTTP 502');
    } finally {
      globalThis.fetch = originalFetch;
    }
  });

  test('surfaces structured JSON error messages when available', async () => {
    const originalFetch = globalThis.fetch;
    try {
      Object.defineProperty(globalThis, 'fetch', {
        configurable: true,
        writable: true,
        value: () =>
          Promise.resolve(Response.json({ error: 'loopback host required' }, { status: 403 })),
      });
      await expect(hostServices.installUpdate('0.3.0')).rejects.toThrow('loopback host required');
    } finally {
      globalThis.fetch = originalFetch;
    }
  });
});
