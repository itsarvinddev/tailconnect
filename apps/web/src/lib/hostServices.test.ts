import { describe, expect, test } from 'bun:test';
import type { InputEvent } from '@tailconnect/protocol';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { HostServiceControls } from '../components/capture/HostServicesPanel';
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
import { setLocale } from './i18n';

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

  const linux: SecureDesktopStatus = {
    ...mac,
    platform: 'linux',
    installed: false,
    remote_unlock_supported: true,
  };
  const windows: SecureDesktopStatus = {
    ...mac,
    platform: 'windows',
    remote_unlock_supported: true,
  };

  function controls(status: SecureDesktopStatus) {
    setLocale('en');
    return renderToStaticMarkup(
      createElement(HostServiceControls, { status, busy: false, onConfigure() {} }),
    );
  }

  test('legacy engines only offer the switch on a supported Mac that reports the setting', () => {
    expect(showRemoteUnlockSwitch(mac)).toBe(true);
    expect(showRemoteUnlockSwitch({ ...mac, remote_unlock_enabled: true })).toBe(true);
    expect(showRemoteUnlockSwitch({ ...mac, remote_unlock_enabled: undefined })).toBe(false);
    expect(showRemoteUnlockSwitch({ ...mac, remote_unlock_supported: false })).toBe(false);
    expect(showRemoteUnlockSwitch({ ...mac, supported: false })).toBe(false);
    expect(showRemoteUnlockSwitch({ ...mac, platform: 'windows' })).toBe(false);
    expect(showRemoteUnlockSwitch({ ...mac, platform: 'linux' })).toBe(false);
    expect(showRemoteUnlockSwitch(null)).toBe(false);
  });

  test('Mac setup installs the helper with the switch and keeps the approval notice', () => {
    const missing = { ...mac, installed: false, ready: false };
    expect(remoteUnlockSwitchActions(missing)).toEqual(['install', 'unlock_on']);
    expect(controls(missing)).toContain('operating system will request approval');
    expect(remoteUnlockSwitchActions(mac)).toEqual(['unlock_on']);
    expect(remoteUnlockSwitchActions({ ...missing, remote_unlock_enabled: true })).toEqual([
      'unlock_off',
    ]);
    expect(remoteUnlockToggleAction(false)).toBe('unlock_on');
    expect(remoteUnlockToggleAction(true)).toBe('unlock_off');
  });

  test('Windows requires separate installation consent before offering the switch', () => {
    const missing = { ...windows, installed: false, ready: false };
    expect(remoteUnlockSwitchActions(missing)).toEqual([]);
    const setup = controls(missing);
    expect(setup).toContain('type="checkbox"');
    expect(setup).toContain('Windows will request approval');
    expect(setup).toMatch(/<button[^>]*disabled=""[^>]*>Install system service/);
    expect(setup).not.toContain('role="switch"');
    expect(remoteUnlockSwitchActions(windows)).toEqual(['unlock_on']);
    const configured = controls(windows);
    expect(configured).toContain('role="switch"');
    expect(configured).toContain('Remove system service');
    expect(configured).not.toContain('Mac password');
    const lost = { ...missing, remote_unlock_enabled: true };
    expect(remoteUnlockSwitchActions(lost)).toEqual(['unlock_off']);
    expect(controls(lost)).toContain('aria-checked="true"');
  });

  test('Linux controls have no installer and distinguish readiness from the saved switch', () => {
    expect(remoteUnlockSwitchActions(linux)).toEqual(['unlock_on']);
    const unavailable = {
      ...linux,
      installed: true,
      ready: false,
      hint: 'Sharing paused',
      remote_unlock_enabled: true,
    };
    expect(remoteUnlockSwitchActions(unavailable)).toEqual(['unlock_off']);
    const html = controls(unavailable);
    expect(html).toContain('Wayland');
    expect(html).toContain('Control unavailable');
    expect(html).toContain('Sharing paused');
    expect(html).toContain('aria-checked="true"');
    for (const state of [linux, unavailable]) {
      expect(controls(state)).not.toMatch(/system service|Mac password|Not installed/);
    }
    const unsupported = { ...linux, supported: false, ready: false };
    expect(remoteUnlockSwitchActions(unsupported)).toEqual([]);
    expect(controls(unsupported)).not.toContain('role="switch"');
  });

  test('a missing or locked console can only be switched off', () => {
    for (const host of [linux, windows]) {
      for (const missing of [
        { ...host, ready: false },
        { ...host, console_session: 'locked' as const },
      ]) {
        expect(remoteUnlockSwitchActions(missing)).toEqual([]);
        expect(controls(missing)).toMatch(
          /<button[^>]*role="switch"[^>]*disabled=""|<button[^>]*disabled=""[^>]*role="switch"/,
        );
        expect(remoteUnlockSwitchActions({ ...missing, remote_unlock_enabled: true })).toEqual([
          'unlock_off',
        ]);
      }
    }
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
      await expect(hostServices.secureStatus()).rejects.toThrow(
        'Something went wrong on the computer you are using.',
      );
      await expect(hostServices.updateStatus()).rejects.toThrow(
        'Something went wrong on the computer you are using.',
      );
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
