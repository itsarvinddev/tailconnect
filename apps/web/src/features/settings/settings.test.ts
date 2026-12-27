import { describe, expect, test } from 'bun:test';
import type { HealthResponse, ReadinessCheck, TailnetStatusResponse } from '@tailconnect/protocol';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { computeSetupChecklist } from '../../components/onboarding/setupChecklist';
import { PalettePicker } from '../../components/PalettePicker';
import { setLocale } from '../../lib/i18n';
import { PALETTES } from '../../lib/theme';
import { settingsEn } from '../../locales/settingsEn';
import { settingsTranslations } from '../../locales/settingsTranslations';
import { ThisComputer } from '../home/ThisComputer';
import { TailnetOverview } from './NetworkSettings';
import { ReadinessPanel } from './ReadinessPanel';

test('each palette preview has its own Pointer T gradients', () => {
  setLocale('en');
  const html = renderToStaticMarkup(createElement(PalettePicker));
  const previews = html.match(/<label\b.*?<\/label>/g) ?? [];
  expect(previews).toHaveLength(PALETTES.length);
  for (const [index, preview] of previews.entries()) {
    expect(preview).toContain(`data-palette="${PALETTES[index]}"`);
    expect(preview).toContain('var(--logo-letter,');
    expect(preview).toContain('var(--logo-pointer,');
  }
  const ids = [...html.matchAll(/<linearGradient id="([^"]+)"/g)].map((match) => match[1]);
  expect(new Set(ids).size).toBe(PALETTES.length * 2);
});

const health = {
  status: 'ok',
  machine_name: 'Studio',
  host_os: 'darwin',
  screen_recording_ready: true,
  input_ready: false,
} as HealthResponse;
const status = {
  mode: 'tailnet',
  ready: true,
  self_login: 'me@example.com',
  self_display_name: 'Maya',
  tailnet_name: 'studio.test',
  magic_dns_name: 'studio-mac.studio.test',
  tailnet_ips: ['100.64.0.1', 'fd00::1'],
  loopback_proxy_addr: '127.0.0.1:9000',
  capabilities: { https_enabled: true, magic_dns_enabled: true, funnel_capable: true },
} as TailnetStatusResponse;
const screen: ReadinessCheck = {
  id: 'screen_capture',
  ready: true,
  required: true,
  title: 'Native Screen Capture',
  detail: 'ScreenCaptureKit',
};
const input = {
  ...screen,
  id: 'remote_hid',
  ready: false,
  required: false,
  detail: 'darwin-cgevent',
};

function renderChecks(checks: ReadinessCheck[], host = 'darwin/arm64', error?: Error) {
  setLocale('en');
  return renderToStaticMarkup(
    createElement(ReadinessPanel, {
      readiness: { checks, host_os: host, panic_hotkey: '', all_ready: false },
      health,
      status,
      loading: false,
      error,
      refresh() {},
      onNetwork() {},
    }),
  );
}

describe('host checks', () => {
  test('an optional failure leaves the required checks ready and stays above passing details', () => {
    const html = renderChecks([screen, input]);
    expect(html).toContain('All required checks passed');
    expect(html).toContain('Optional');
    expect(html).toContain('Open Accessibility settings');
    expect(html.indexOf('Open Accessibility settings')).toBeLessThan(
      html.indexOf('Screen sharing'),
    );
    expect(html).toMatch(/<details[^>]*>.*<\/summary>.*ScreenCaptureKit.*<\/details>/);
    expect(html).not.toContain('Open Screen Recording settings');
  });

  test('a required failure comes first even without server guidance', () => {
    const html = renderChecks([
      { ...input, id: 'remote_input' },
      { ...screen, ready: false },
    ]);
    expect(html).toContain('Action needed');
    expect(html).not.toContain('All required checks passed');
    expect(html).toContain('Open Screen Recording settings');
    expect(html).toContain('Open Accessibility settings');
    expect(html.indexOf('Screen sharing')).toBeLessThan(html.indexOf('Remote keyboard and mouse'));
  });

  test('a lock restriction and an unlock lease never suggest changing Accessibility', () => {
    const locked = renderChecks([
      screen,
      { ...input, detail: 'darwin-locked-pointer', ready: true },
    ]);
    expect(locked).toContain('Pointer requests only');
    expect(locked).not.toContain('Open Accessibility settings');
    const lease = renderChecks([screen, { ...input, detail: 'darwin-locked-full', ready: true }]);
    expect(lease).toContain('Remote unlock on');
    expect(lease).not.toContain('Open Accessibility settings');
  });

  test('empty, stale or unsupported results cannot offer irrelevant permission actions', () => {
    expect(renderChecks([])).toContain(settingsEn['settings.noChecks']);
    const offline = renderChecks([screen], 'darwin/arm64', new Error('host offline'));
    expect(offline).not.toContain('All required checks passed');
    expect(offline).toContain('Retry');
    const windows = renderChecks([{ ...screen, ready: false }, input], 'windows/amd64');
    expect(windows).not.toContain('Open Accessibility settings');
    expect(windows).not.toContain('Open Screen Recording settings');
  });
});

function overview(tailnetStatus: TailnetStatusResponse | null) {
  setLocale('en');
  return renderToStaticMarkup(createElement(TailnetOverview, { tailnetStatus }));
}

test('network shows identity and individual copies for hostname, IPs and proxy', () => {
  const html = overview(status);
  for (const text of [
    'Connected',
    'Maya',
    'me@example.com',
    'studio-mac.studio.test',
    '100.64.0.1',
    'fd00::1',
    '127.0.0.1:9000',
  ]) {
    expect(html).toContain(text);
  }
  expect(html.match(/aria-label="Copy"/g)).toHaveLength(4);
});

test('network keeps unavailable, disconnected and local status distinct', () => {
  const disconnected = overview({ ...status, ready: false });
  expect(disconnected).toContain('Offline');
  expect(disconnected).toContain('Sign in to Tailscale');
  expect(disconnected).not.toContain('Local mode');
  expect(disconnected).not.toContain('aria-label="Copy"');
  const local = overview({ ...status, mode: 'dev-local' });
  expect(local).toContain('Local mode');
  expect(local).not.toContain('Sign in to Tailscale');
  expect(local).not.toContain('me@example.com');
  expect(overview(null)).toContain(settingsEn['settings.loadError']);
});

function computer(tailnetStatus: TailnetStatusResponse | null, error: string | null = null) {
  setLocale('en');
  return renderToStaticMarkup(
    createElement(ThisComputer, {
      health,
      tailnetStatus,
      address: 'studio-mac.studio.test',
      setup: computeSetupChecklist(health, tailnetStatus),
      onSetPublic: async () => {},
      onRefresh: async () => {},
      onClose() {},
      onNavigate() {},
      error,
    }),
  );
}

test('This computer puts incomplete setup ahead of ready services and guest options', () => {
  const html = computer(status);
  expect(html).toContain('2 of 3 required checks passed');
  expect(html).toContain('Open Accessibility settings');
  expect(html.indexOf('Remote keyboard and mouse')).toBeLessThan(html.indexOf('Screen sharing'));
  expect(html.indexOf('Screen sharing')).toBeLessThan(html.indexOf('Public invite'));
  expect(computer(null)).toContain('Status unavailable');
  expect(computer({ ...status, mode: 'dev-local' })).not.toContain('Public invite');
  const offline = computer(status, 'host offline');
  expect(offline).not.toContain('Open Accessibility settings');
  expect(offline).toContain('Retry');
});

test('every setup progress translation includes both counts', () => {
  for (const table of Object.values(settingsTranslations)) {
    expect(table['settings.progress']).toContain('{done}');
    expect(table['settings.progress']).toContain('{total}');
  }
});

describe('first-run setup', () => {
  test('a Mac host without the native app can still finish the screen step', () => {
    const step = (capture_ready: boolean, screen_recording_ready?: boolean) =>
      computeSetupChecklist(
        { ...health, capture_ready, screen_recording_ready },
        status,
      ).steps.find((item) => item.id === 'screen');
    expect(step(true)?.done).toBe(true);
    expect(step(false)?.done).toBe(false);
    expect(step(true, false)?.done).toBe(false);
  });

  test('a missing permission says why, and keeps the technical text behind details', () => {
    const html = renderChecks([{ ...input, guidance: 'sudo usermod -aG input' }], 'linux/amd64');
    expect(html).toContain('can use your mouse and keyboard');
    expect(html).toContain('Allow control');
    expect(html).toMatch(/<details[^>]*><summary[^>]*>Technical details<\/summary>/);
  });

  test('a signed-out host offers sign-in on the check itself', () => {
    const html = renderChecks([
      { ...screen, id: 'tailnet_transport', ready: false, title: 'Tailscale Mesh Transport' },
    ]);
    expect(html).toContain('Sign in so your other devices');
  });
});
