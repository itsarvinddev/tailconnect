import { describe, expect, it } from 'bun:test';
import type { HealthResponse, TailnetStatusResponse } from '@tailassist/protocol';
import { computeSetupChecklist, detectHostPlatform } from './setupChecklist';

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
        magic_dns_name: 'tailassist-2.tailabc123.ts.net',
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
});
