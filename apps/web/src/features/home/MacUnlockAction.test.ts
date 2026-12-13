import { expect, test } from 'bun:test';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { ApiError } from '../../lib/api';
import { setLocale } from '../../lib/i18n';
import {
  canShowMacUnlock,
  MacSessionPane,
  MacUnlockAction,
  macUnlockError,
} from './MacUnlockAction';

test('Mac sign-in is limited to the local Linux dashboard without an active proxy', () => {
  for (const host of ['127.0.0.1', 'localhost', '[::1]', '::1']) {
    expect(canShowMacUnlock('linux', host, '')).toBe(true);
    expect(canShowMacUnlock('linux/amd64', host, '')).toBe(true);
    expect(canShowMacUnlock('linux/arm64', host, '/api/remote/https/foo')).toBe(false);
    expect(canShowMacUnlock('linux/amd64', host, '/api/tailcat/proxy/abc')).toBe(false);
  }
  for (const os of [undefined, '', 'darwin/arm64', 'windows/amd64', 'notlinux']) {
    expect(canShowMacUnlock(os, 'localhost', '')).toBe(false);
  }
  for (const host of ['100.100.10.20', 'localhost.example', '127.0.0.1.evil', 'peer.ts.net']) {
    expect(canShowMacUnlock('linux', host, '')).toBe(false);
  }
});

test('initial action has no credential form, device selection or auto-launch, and explains busy state', () => {
  setLocale('en');
  const ready = renderToStaticMarkup(createElement(MacUnlockAction, { busy: false }));
  expect(ready).toContain('Unlock Mac');
  expect(ready).not.toContain('<input');
  expect(ready).not.toContain('<iframe');
  expect(ready).not.toContain('Start Mac session');
  expect(ready).not.toContain('disabled=""');
  const busy = renderToStaticMarkup(createElement(MacUnlockAction, { busy: true }));
  expect(busy).toContain('disabled=""');
  expect(busy).toContain('End active rooms');
});

test('Mac viewer errors use local guidance and never expose untrusted error text', () => {
  for (const suffix of [
    'busy',
    'unavailable',
    'identity',
    'unreachable',
    'unsupported',
    'viewer',
    'failed',
  ]) {
    expect(macUnlockError(new ApiError('/private/error', 409, `mac_unlock_${suffix}`))).toBe(
      `host.macUnlock${suffix[0].toUpperCase()}${suffix.slice(1)}`,
    );
  }
  expect(macUnlockError(new Error('/private/error'))).toBe('host.macUnlockFailed');
});

test('the live session embeds one isolated frame with its own disconnect action', () => {
  setLocale('en');
  const origin = 'http://127.0.0.1:39877';
  const ticket = 'a'.repeat(43);
  const session = { name: 'My Mac', ip: '100.64.6.9', origin, src: `${origin}/#${ticket}` };
  const html = renderToStaticMarkup(
    createElement(MacSessionPane, {
      session,
      warning: 'host.macViewerStatusFailed',
      onDisconnect() {},
      onFailure() {},
    }),
  );
  expect(html).toContain('My Mac');
  expect(html).toContain('100.64.6.9');
  expect(html).toContain('Disconnect');
  expect(html).toContain('may lock the Mac again');
  expect(html).toContain('Could not check the session status');
  expect(html).not.toContain('<form');
  expect(html).not.toContain('<input');
  expect(html).not.toContain('href=');
  expect(html).toContain(`src="${session.src}"`);
  expect(html.split(ticket)).toHaveLength(2);
  expect(html).toContain('sandbox="allow-scripts allow-same-origin"');
  expect(html.toLowerCase()).toContain('referrerpolicy="no-referrer"');
  for (const name of [
    'clipboard-read',
    'clipboard-write',
    'camera',
    'microphone',
    'display-capture',
  ]) {
    expect(html).toContain(`${name} &#x27;none&#x27;`);
  }
});
