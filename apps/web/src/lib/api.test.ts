import { describe, expect, test } from 'bun:test';
import type { Room, TailnetStatusResponse } from '@tailassist/protocol';
import { api } from './api';

const BASE_ROOM: Room = {
  id: 'rm_abc123',
  title: 'Host Screen',
  mode: 'private_tailnet',
  host_name: 'tailassist',
  token: 'g_tok123',
  pin: '123456',
  share_path: '/?room=rm_abc123&token=g_tok123',
  created_at: '2026-12-10T00:00:00Z',
  expires_at: '2026-12-10T01:00:00Z',
  closed: false,
  participants: [],
  pending_count: 0,
  approved_count: 1,
};

const READY_TAILNET: TailnetStatusResponse = {
  mode: 'tailnet',
  hostname: 'tailassist',
  backend_state: 'Running',
  ready: true,
  funnel_active: false,
  magic_dns_name: 'tailassist.tailabc123.ts.net',
  tailnet_ips: ['100.64.2.76', 'fd7a:115c:a1e0::1'],
  capabilities: {
    magic_dns_enabled: true,
    https_enabled: true,
    funnel_capable: false,
  },
  peer_count: 2,
  online_peer_count: 2,
};

describe('api share URL builders', () => {
  test('builds HTTPS MagicDNS link when tailnet HTTPS is enabled', () => {
    expect(api.shareURL(BASE_ROOM, READY_TAILNET)).toBe(
      'https://tailassist.tailabc123.ts.net/?room=rm_abc123&token=g_tok123',
    );
  });

  test('builds direct Tailscale IPv4 DNS-bypass link', () => {
    expect(api.shareIPURL(BASE_ROOM, READY_TAILNET)).toBe(
      'http://100.64.2.76/?room=rm_abc123&token=g_tok123',
    );
  });

  test('builds Funnel URL when guest_funnel mode and funnel_active are true', () => {
    const funnelRoom: Room = { ...BASE_ROOM, mode: 'guest_funnel' };
    const funnelStatus: TailnetStatusResponse = {
      ...READY_TAILNET,
      funnel_active: true,
      funnel_url: 'https://tailassist.tailabc123.ts.net',
    };
    expect(api.shareURL(funnelRoom, funnelStatus)).toBe(
      'https://tailassist.tailabc123.ts.net/?room=rm_abc123&token=g_tok123',
    );
  });

  test('returns null IP link in dev-local mode', () => {
    const devStatus: TailnetStatusResponse = {
      ...READY_TAILNET,
      mode: 'dev-local',
      tailnet_ips: [],
    };
    expect(api.shareIPURL(BASE_ROOM, devStatus)).toBeNull();
  });
});
