import { describe, expect, test } from 'bun:test';
import type { Room, TailnetStatusResponse } from '@tailconnect/protocol';
import { api } from './api';

const BASE_ROOM: Room = {
  id: 'rm_abc123',
  title: 'Host Screen',
  mode: 'private_tailnet',
  host_name: 'tailconnect',
  token: 'g_tok123',
  pin: '123456',
  require_pin: true,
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
  hostname: 'tailconnect',
  backend_state: 'Running',
  ready: true,
  funnel_active: false,
  magic_dns_name: 'tailconnect.tailabc123.ts.net',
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
      'https://tailconnect.tailabc123.ts.net/?room=rm_abc123&token=g_tok123',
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
      funnel_url: 'https://tailconnect.tailabc123.ts.net:8443',
    };
    expect(api.shareURL(funnelRoom, funnelStatus)).toBe(
      'https://tailconnect.tailabc123.ts.net:8443/?room=rm_abc123&token=g_tok123',
    );
  });

  test('keeps private_tailnet room invite on MagicDNS URL even when Funnel is active', () => {
    const funnelStatus: TailnetStatusResponse = {
      ...READY_TAILNET,
      funnel_active: true,
      funnel_url: 'https://tailconnect.tailabc123.ts.net:8443',
    };
    expect(api.shareURL(BASE_ROOM, funnelStatus)).toBe(
      'https://tailconnect.tailabc123.ts.net/?room=rm_abc123&token=g_tok123',
    );
  });

  test('returns null IP link for direct_network rooms even when tailnet is ready', () => {
    const directRoom: Room = { ...BASE_ROOM, mode: 'direct_network' };
    expect(api.shareIPURL(directRoom, READY_TAILNET)).toBeNull();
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

test('join credentials stay scoped to the request host when the active proxy changes', async () => {
  const { setApiBasePath, getApiBasePath } = await import('./remoteTarget');
  const { participantSession } = await import('./participantSession');
  const originalFetch = globalThis.fetch;
  const previous = getApiBasePath();
  let resolveResponse!: (response: Response) => void;
  const pending = new Promise<Response>((resolve) => {
    resolveResponse = resolve;
  });
  const scopeA = '/api/remote/https/late-host-a';
  const scopeB = '/api/remote/https/late-host-b';
  let requested = '';
  try {
    Object.defineProperty(globalThis, 'fetch', {
      configurable: true,
      writable: true,
      value: (url: string) => {
        requested = String(url);
        return pending;
      },
    });
    setApiBasePath(scopeA);
    const join = api.requestJoin('rm_late', {
      token: 'invitation',
      pin: '123456',
      display_name: 'Guest',
    });
    setApiBasePath(scopeB);
    resolveResponse(
      Response.json({
        room_id: 'rm_late',
        participant: { id: 'p_late' },
        session_token: 'late-a-secret',
      }),
    );
    await join;
    expect(requested.startsWith(scopeA)).toBe(true);
    expect(participantSession('rm_late', 'p_late', scopeA)).toBe('late-a-secret');
    expect(participantSession('rm_late', 'p_late', scopeB)).toBe('');
  } finally {
    globalThis.fetch = originalFetch;
    setApiBasePath(previous);
  }
});

test('openExternalURL always targets local host /api/system/open-url', async () => {
  const { setApiBasePath, getApiBasePath } = await import('./remoteTarget');
  const originalFetch = globalThis.fetch;
  const previous = getApiBasePath();
  let requestedURL = '';
  let requestedBody = '';
  try {
    Object.defineProperty(globalThis, 'fetch', {
      configurable: true,
      writable: true,
      value: (url: string, init?: RequestInit) => {
        requestedURL = String(url);
        requestedBody = String(init?.body ?? '');
        return Promise.resolve(
          Response.json({
            opened: true,
            url: 'https://login.tailscale.com/a/test123',
          }),
        );
      },
    });
    setApiBasePath('/api/remote/https/some-peer');
    const res = await api.openExternalURL('https://login.tailscale.com/a/test123');
    expect(res.opened).toBe(true);
    expect(requestedURL).toBe('/api/system/open-url');
    expect(JSON.parse(requestedBody)).toEqual({ url: 'https://login.tailscale.com/a/test123' });
  } finally {
    globalThis.fetch = originalFetch;
    setApiBasePath(previous);
  }
});

test('sends X-Participant-Session header on HTTP room routes without session_token in URL', async () => {
  const { clearRoomParticipantSessions, rememberParticipantSession } = await import(
    './participantSession'
  );
  const originalFetch = globalThis.fetch;
  const calls: Array<{ url: string; headers: Record<string, string> }> = [];
  rememberParticipantSession({
    room_id: 'rm_hdr',
    participant: { id: 'p_viewer' },
    session_token: 'secret-header-token',
  });
  try {
    Object.defineProperty(globalThis, 'fetch', {
      configurable: true,
      writable: true,
      value: (url: string, init?: RequestInit) => {
        calls.push({
          url: String(url),
          headers: (init?.headers ?? {}) as Record<string, string>,
        });
        if (String(url).endsWith('/chunks')) {
          return Promise.resolve(
            new Response(new Uint8Array([1, 2, 3]), {
              status: 200,
              headers: { 'Content-Type': 'image/png' },
            }),
          );
        }
        return Promise.resolve(Response.json({ messages: [], transfers: [], id: 'tr_1' }));
      },
    });

    await api.getRoomChat('rm_hdr', { participantId: 'p_viewer', token: 'room-tok' });
    await api.listRoomTransfers('rm_hdr', 'p_viewer', 'room-tok');
    await api.uploadRoomTransferChunk(
      'rm_hdr',
      'tr_1',
      'p_viewer',
      'room-tok',
      0,
      new Uint8Array([9]).buffer,
    );
    const blob = await api.fetchRoomTransferBlob('rm_hdr', 'tr_1', 'room-tok', 'p_viewer');
    expect(blob.size).toBe(3);

    await api.getRoomInputStatus({
      roomId: 'rm_hdr',
      participantId: 'p_viewer',
      token: 'room-tok',
    });
    expect(calls).toHaveLength(5);
    expect(calls[4].url).toBe('/api/rooms/rm_hdr/input-status');
    expect(calls[4].headers['X-Room-Token']).toBe('room-tok');
    expect(calls[4].headers['X-Participant-ID']).toBe('p_viewer');
    for (const call of calls) {
      expect(call.url).not.toContain('session_token');
      expect(call.url).not.toContain('secret-header-token');
      expect(call.headers['X-Participant-Session']).toBe('secret-header-token');
    }
    const blobCall = calls[3];
    expect(blobCall.url).toBe('/api/rooms/rm_hdr/transfers/tr_1/chunks');
    expect(blobCall.url).not.toContain('room-tok');
    expect(blobCall.headers['X-Room-Token']).toBe('room-tok');
    expect(blobCall.headers['X-Participant-ID']).toBe('p_viewer');
  } finally {
    globalThis.fetch = originalFetch;
    clearRoomParticipantSessions('rm_hdr');
  }
});

test('privacy screen API calls GET/POST /api/system/privacy-screen with optional room auth headers', async () => {
  const { clearRoomParticipantSessions, rememberParticipantSession } = await import(
    './participantSession'
  );
  const originalFetch = globalThis.fetch;
  const calls: Array<{
    url: string;
    method: string;
    headers: Record<string, string>;
    body?: string;
  }> = [];
  rememberParticipantSession({
    room_id: 'rm_priv',
    participant: { id: 'p_ctrl' },
    session_token: 'priv-sess-tok',
  });
  try {
    Object.defineProperty(globalThis, 'fetch', {
      configurable: true,
      writable: true,
      value: (url: string, init?: RequestInit) => {
        calls.push({
          url: String(url),
          method: init?.method ?? 'GET',
          headers: (init?.headers ?? {}) as Record<string, string>,
          body: init?.body ? String(init.body) : undefined,
        });
        return Promise.resolve(
          Response.json({
            supported: true,
            enabled: init?.method === 'POST',
            backend: 'macos-cgs',
          }),
        );
      },
    });

    const hostStatus = await api.getPrivacyScreenStatus();
    expect(hostStatus.supported).toBe(true);
    expect(hostStatus.enabled).toBe(false);

    const toggled = await api.setPrivacyScreen(true, {
      roomId: 'rm_priv',
      participantId: 'p_ctrl',
      token: 'room-secret',
    });
    expect(toggled.enabled).toBe(true);

    expect(calls).toHaveLength(2);
    expect(calls[0].url).toBe('/api/system/privacy-screen');
    expect(calls[0].method).toBe('GET');
    expect(calls[0].headers['X-Participant-Session']).toBeUndefined();

    expect(calls[1].url).toBe('/api/system/privacy-screen');
    expect(calls[1].method).toBe('POST');
    expect(calls[1].body).toBe(JSON.stringify({ enabled: true }));
    expect(calls[1].headers['X-Room-ID']).toBe('rm_priv');
    expect(calls[1].headers['X-Room-Token']).toBe('room-secret');
    expect(calls[1].headers['X-Participant-ID']).toBe('p_ctrl');
    expect(calls[1].headers['X-Participant-Session']).toBe('priv-sess-tok');
  } finally {
    globalThis.fetch = originalFetch;
    clearRoomParticipantSessions('rm_priv');
  }
});

test('direct network API reads and updates passphrase, revocation, and revoke_on_disable options', async () => {
  const originalFetch = globalThis.fetch;
  const calls: Array<{ url: string; method: string; body?: string }> = [];
  try {
    Object.defineProperty(globalThis, 'fetch', {
      configurable: true,
      writable: true,
      value: (url: string, init?: RequestInit) => {
        calls.push({
          url: String(url),
          method: init?.method ?? 'GET',
          body: init?.body ? String(init.body) : undefined,
        });
        return Promise.resolve(
          Response.json({
            enabled: true,
            urls: ['https://192.168.1.5:7444/?token=abc'],
            has_passphrase: true,
            revoke_on_disable: false,
          }),
        );
      },
    });

    const st = await api.getDirectNetworkStatus();
    expect(st.has_passphrase).toBe(true);
    expect(st.revoke_on_disable).toBe(false);

    await api.updateDirectNetwork({ passphrase: 'secret-lan' });
    await api.updateDirectNetwork({ clear_passphrase: true });
    await api.updateDirectNetwork({ revoke_sessions: true });
    await api.updateDirectNetwork({ revoke_on_disable: true });

    expect(calls.map((c) => c.url)).toEqual([
      '/api/network/direct',
      '/api/network/direct',
      '/api/network/direct',
      '/api/network/direct',
      '/api/network/direct',
    ]);
    expect(calls[1].body).toBe(JSON.stringify({ passphrase: 'secret-lan' }));
    expect(calls[2].body).toBe(JSON.stringify({ clear_passphrase: true }));
    expect(calls[3].body).toBe(JSON.stringify({ revoke_sessions: true }));
    expect(calls[4].body).toBe(JSON.stringify({ revoke_on_disable: true }));
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('shareIPURL returns null for tailcat rooms and tailcat API endpoints round-trip payloads', async () => {
  const tailcatRoom: Room = { ...BASE_ROOM, mode: 'tailcat' };
  expect(api.shareIPURL(tailcatRoom, READY_TAILNET)).toBeNull();

  const calls: Array<{ url: string; method: string; body?: string }> = [];
  const originalFetch = globalThis.fetch;
  globalThis.fetch = Object.assign(
    async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === 'string' ? input : input.toString();
      calls.push({
        url,
        method: init?.method ?? 'GET',
        body: typeof init?.body === 'string' ? init.body : undefined,
      });
      if (url.endsWith('/connect')) {
        return new Response(
          JSON.stringify({
            active: true,
            target_address: 'tcSample12345678901234567890',
            local_url: 'http://127.0.0.1:54321',
            turn_port: 54322,
            path: 'direct',
          }),
        );
      }
      return new Response(
        JSON.stringify({
          enabled: true,
          address: 'tcSample12345678901234567890',
          connected_peers: 0,
          peers: [],
          turn_active: true,
        }),
      );
    },
    { preconnect: originalFetch.preconnect },
  );

  try {
    const hostSt = await api.getTailcatStatus();
    expect(hostSt.enabled).toBe(true);
    await api.updateTailcat({ rotate_address: true });
    const clientSt = await api.connectTailcat({
      address: 'tcSample12345678901234567890',
    });
    expect(clientSt.local_url).toBe('http://127.0.0.1:54321');
    expect(calls.map((c) => `${c.method} ${c.url}`)).toEqual([
      'GET /api/network/tailcat',
      'POST /api/network/tailcat',
      'POST /api/network/tailcat/connect',
    ]);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('Mac discovery and approval stay local and never send a target address or room credentials', async () => {
  const { getApiBasePath, setApiBasePath } = await import('./remoteTarget');
  const originalFetch = globalThis.fetch;
  const previous = getApiBasePath();
  const calls: { path: string; init: RequestInit }[] = [];
  const inventory = {
    devices: [{ id: 'stable-owner-device', name: 'My Mac', ip: '100.100.10.20' }],
    viewer_available: true,
  };
  const launch = {
    launched: true,
    viewer_origin: 'http://127.0.0.1:43210',
    ticket: 'a'.repeat(43),
  };
  try {
    Object.defineProperty(globalThis, 'fetch', {
      configurable: true,
      writable: true,
      value: async (path: string, init: RequestInit) => {
        calls.push({ path, init });
        if (path.endsWith('/session')) return Response.json({ active: init.method !== 'POST' });
        return Response.json(init.method === 'POST' ? launch : inventory);
      },
    });
    setApiBasePath('/api/remote/https/other-computer');
    const controller = new AbortController();
    expect(await api.getMacUnlockDevices(controller.signal)).toEqual(inventory);
    expect(calls).toHaveLength(1);
    expect(calls[0].init.method ?? 'GET').toBe('GET');
    expect(calls[0].init.body).toBeUndefined();
    expect(calls[0].init.signal).toBe(controller.signal);
    expect(calls[0].init.cache).toBe('no-store');

    setApiBasePath('/api/tailcat/proxy/other-computer');
    expect(await api.launchMacViewer(inventory.devices[0].id, controller.signal)).toEqual(launch);
    expect(calls).toHaveLength(2);
    expect(calls[1].init.method).toBe('POST');
    expect(calls[1].init.cache).toBe('no-store');
    expect(calls[1].init.signal).toBe(controller.signal);
    expect(JSON.parse(String(calls[1].init.body))).toEqual({
      device_id: 'stable-owner-device',
      approve: true,
    });
    expect(await api.getMacViewerSession(controller.signal)).toEqual({ active: true });
    expect(calls[2].init.method ?? 'GET').toBe('GET');
    expect(calls[2].init.cache).toBe('no-store');
    expect(calls[2].init.body).toBeUndefined();
    expect(await api.disconnectMacViewer(controller.signal)).toEqual({ active: false });
    expect(calls[3].init.method).toBe('POST');
    expect(JSON.parse(String(calls[3].init.body))).toEqual({ disconnect: true });
    expect(calls).toHaveLength(4);
    for (const [index, { path, init }] of calls.entries()) {
      expect(path).toBe(index < 2 ? '/api/local/mac-unlock' : '/api/local/mac-unlock/session');
      expect(init.redirect).toBe('error');
      expect(init.headers).toEqual({ 'Content-Type': 'application/json' });
    }
  } finally {
    globalThis.fetch = originalFetch;
    setApiBasePath(previous);
  }
});
