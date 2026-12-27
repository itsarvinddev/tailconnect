import { describe, expect, it } from 'bun:test';
import type { HealthResponse, TailnetStatusResponse } from '@tailconnect/protocol';
import { ApiError } from '../../lib/api';
import {
  computeSetupChecklist,
  detectHostPlatform,
  openExternalWithFallback,
} from './setupChecklist';

function baseHealth(overrides: Partial<HealthResponse> = {}): HealthResponse {
  return {
    status: 'ok',
    version: '0.2.0',
    mode: 'tailnet',
    hostname: 'macbook',
    host_os: 'darwin/arm64',
    input_ready: false,
    capture_ready: true,
    audio_ready: true,
    screen_recording_ready: false,
    tailnet_ready: false,
    funnel_active: false,
    embedded_ui: true,
    active_rooms: 0,
    uptime_sec: 5,
    timestamp: new Date().toISOString(),
    ...overrides,
  };
}

function baseTailnet(overrides: Partial<TailnetStatusResponse> = {}): TailnetStatusResponse {
  return {
    mode: 'tailnet',
    ready: false,
    hostname: 'macbook',
    backend_state: 'NeedsLogin',
    funnel_active: false,
    peer_count: 0,
    online_peer_count: 0,
    capabilities: {
      funnel_capable: false,
      magic_dns_enabled: true,
      https_enabled: false,
    },
    ...overrides,
  };
}

describe('First-run setup checklist state', () => {
  it('detects host platforms accurately', () => {
    expect(detectHostPlatform('darwin/arm64')).toBe('darwin');
    expect(detectHostPlatform('windows/amd64')).toBe('windows');
    expect(detectHostPlatform('linux/amd64')).toBe('linux');
    expect(detectHostPlatform('')).toBe('unknown');
  });

  it('reports a locked pointer lease separately from full mouse and keyboard readiness', () => {
    const summary = computeSetupChecklist(
      baseHealth({
        input_backend: 'darwin-locked-pointer',
        input_ready: true,
        input_hint: 'A pointer request can leave the cursor hidden.',
        screen_recording_ready: true,
      }),
      baseTailnet({ ready: true }),
    );
    const control = summary.steps.find((s) => s.id === 'control');
    expect(control?.done).toBe(false);
    expect(control?.action).toBe('none');
    expect(control?.description).toContain('hidden');
    expect(summary.allRequiredReady).toBe(false);
  });

  it('treats a Remote unlock lease as working control, not a setup problem', () => {
    const summary = computeSetupChecklist(
      baseHealth({
        input_backend: 'darwin-locked-full',
        input_ready: true,
        input_hint: '',
        screen_recording_ready: true,
      }),
      baseTailnet({ ready: true }),
    );
    const control = summary.steps.find((s) => s.id === 'control');
    expect(control?.done).toBe(true);
    expect(control?.action).toBe('none');
    expect(control?.description).toContain('password');
  });

  it('guides brand-new macOS user through Tailscale, Screen Recording, Accessibility, and Funnel', () => {
    const summary = computeSetupChecklist(
      baseHealth(),
      baseTailnet({ auth_url: 'https://login.tailscale.com/a/abc' }),
    );
    expect(summary.allRequiredReady).toBe(false);
    expect(summary.requiredDone).toBe(0);
    expect(summary.requiredTotal).toBe(3);

    const byId = Object.fromEntries(summary.steps.map((s) => [s.id, s]));
    expect(byId.tailscale.done).toBe(false);
    expect(byId.tailscale.action).toBe('tailscale_login');
    expect(byId.tailscale.externalUrl).toBe('https://login.tailscale.com/a/abc');

    expect(byId.screen.done).toBe(false);
    expect(byId.screen.action).toBe('open_screen_settings');

    expect(byId.control.done).toBe(false);
    expect(byId.control.action).toBe('open_accessibility_settings');

    expect(byId.funnel.optional).toBe(true);
    expect(byId.funnel.done).toBe(false);
  });

  it('marks all required steps ready on macOS once signed in and permissions granted', () => {
    const summary = computeSetupChecklist(
      baseHealth({
        input_ready: true,
        screen_recording_ready: true,
        tailnet_ready: true,
      }),
      baseTailnet({
        ready: true,
        magic_dns_name: 'tailconnect-2.tailabc123.ts.net',
        capabilities: {
          funnel_capable: true,
          magic_dns_enabled: true,
          https_enabled: true,
        },
      }),
    );
    expect(summary.allRequiredReady).toBe(true);
    expect(summary.requiredDone).toBe(3);
    const funnel = summary.steps.find((s) => s.id === 'funnel');
    expect(funnel?.action).toBe('toggle_funnel');
    expect(funnel?.actionLabel).toBe('Enable Funnel');
  });

  it('links to Tailscale Admin DNS when HTTPS certs are off, and ACLs when HTTPS is already enabled', () => {
    const dnsSummary = computeSetupChecklist(
      baseHealth({ host_os: 'linux/amd64', input_ready: true, capture_ready: true }),
      baseTailnet({ ready: true }),
    );
    expect(dnsSummary.allRequiredReady).toBe(true);
    const dnsFunnel = dnsSummary.steps.find((s) => s.id === 'funnel');
    expect(dnsFunnel?.action).toBe('open_tailscale_dns');
    expect(dnsFunnel?.externalUrl).toBe('https://login.tailscale.com/admin/dns');

    const aclSummary = computeSetupChecklist(
      baseHealth({ host_os: 'linux/amd64', input_ready: true, capture_ready: true }),
      baseTailnet({
        ready: true,
        capabilities: {
          magic_dns_enabled: true,
          https_enabled: true,
          funnel_capable: false,
        },
      }),
    );
    const aclFunnel = aclSummary.steps.find((s) => s.id === 'funnel');
    expect(aclFunnel?.externalUrl).toBe('https://login.tailscale.com/admin/acls/file');
    expect(aclFunnel?.actionLabel).toBe('Tailscale Access Controls');
  });

  it('does not fall back to window.open when openExternalURL rejects with HTTP 400', async () => {
    let openedWindow = '';
    await expect(
      openExternalWithFallback('https://evil.example/phish', {
        hostname: '127.0.0.1',
        openViaHost: async () => {
          throw new ApiError('URL host not allowed', 400, 'disallowed_url');
        },
        openWindow: (url) => {
          openedWindow = url;
        },
      }),
    ).rejects.toThrow('URL host not allowed');
    expect(openedWindow).toBe('');
  });

  it('blocks non-http(s) external URLs before touching host API or window.open', async () => {
    let hostCalled = false;
    let windowCalled = false;
    await expect(
      openExternalWithFallback('javascript:alert(1)', {
        hostname: 'remote.ts.net',
        openViaHost: async () => {
          hostCalled = true;
          return { opened: true };
        },
        openWindow: () => {
          windowCalled = true;
        },
      }),
    ).rejects.toThrow('Blocked unsafe external URL');
    expect(hostCalled).toBe(false);
    expect(windowCalled).toBe(false);
  });

  it('falls back to window.open only when local launcher endpoint is unavailable', async () => {
    const opened: string[] = [];
    await openExternalWithFallback('https://login.tailscale.com/admin/dns', {
      hostname: 'localhost',
      openViaHost: async () => {
        throw new ApiError('Not Found', 404);
      },
      openWindow: (url) => opened.push(url),
    });
    await openExternalWithFallback('https://login.tailscale.com/a/abc', {
      hostname: 'localhost',
      openViaHost: async () => {
        throw new TypeError('Failed to fetch');
      },
      openWindow: (url) => opened.push(url),
    });
    await openExternalWithFallback('https://login.tailscale.com/admin/acls/file', {
      hostname: 'macbook.tail.ts.net',
      openViaHost: async () => {
        throw new Error('should not call host on non-localhost');
      },
      openWindow: (url) => opened.push(url),
    });
    expect(opened).toEqual([
      'https://login.tailscale.com/admin/dns',
      'https://login.tailscale.com/a/abc',
      'https://login.tailscale.com/admin/acls/file',
    ]);
  });
});
