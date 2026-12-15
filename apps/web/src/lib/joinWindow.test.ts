import { describe, expect, test } from 'bun:test';
import {
  cleanJoinPin,
  findOpenJoinSession,
  isAllowedProxyPrefix,
  joinClaimKey,
  joinPresenceTarget,
  joinTargetHost,
  parseViewerJoin,
  TAILCAT_CLAIM_KEY,
  TAILCAT_PRESENCE_TARGET,
  toViewerJoinWire,
  type WindowJoin,
} from './joinWindow';
import type { PresenceMap, SessionPresence } from './sessionWindow';

const PIN = '482913';
const TOKEN = 'tok_SecretInvite-123';
const TAILCAT = `tc${'A1_-'.repeat(6)}`;
const NOW = 1_700_000_000_000;

function presence(over: Partial<SessionPresence>): SessionPresence {
  return {
    windowId: 'w1',
    roomId: 'rm_open',
    role: 'viewer',
    kind: 'join',
    label: 'Studio',
    micOn: false,
    camOn: false,
    sharing: false,
    at: NOW,
    ...over,
  };
}

const JOINS: WindowJoin[] = [
  { kind: 'target', target: 'studio.tailabc123.ts.net', pin: PIN },
  { kind: 'target', target: '100.64.1.53' },
  { kind: 'tailcat', address: TAILCAT, pin: PIN, roomId: 'rm_abc', token: TOKEN, hostLabel: 'Mac' },
  { kind: 'tailcat', address: TAILCAT },
  {
    kind: 'invite',
    proxyPrefix: '/api/remote/https/studio.tailabc123.ts.net',
    roomId: 'rm_abc',
    token: TOKEN,
    pin: PIN,
    displayName: 'Ada',
    hostLabel: 'studio',
  },
  { kind: 'invite', proxyPrefix: '', roomId: 'rm_abc', token: TOKEN },
];

describe('viewer join wire format', () => {
  test('every join survives the trip through the ticket unchanged', () => {
    for (const join of JOINS) {
      const wire = JSON.parse(JSON.stringify(toViewerJoinWire(join))) as unknown;
      expect(parseViewerJoin(wire)).toEqual(join);
    }
  });

  test('drops a malformed PIN and a half invite instead of sending them', () => {
    expect(toViewerJoinWire({ kind: 'target', target: 'h', pin: '123' })).toEqual({
      kind: 'target',
      target: 'h',
    });
    expect(toViewerJoinWire({ kind: 'tailcat', address: TAILCAT, roomId: 'rm_a' })).toEqual({
      kind: 'tailcat',
      address: TAILCAT,
    });
    expect(cleanJoinPin('482 913')).toBe(PIN);
    expect(cleanJoinPin('12345')).toBeUndefined();
  });

  test('refuses anything malformed from the exchange', () => {
    for (const raw of [
      null,
      'target',
      { kind: 'bogus', target: 'h' },
      { kind: 'target' },
      { kind: 'target', target: 'a b' },
      { kind: 'target', target: 'h', pin: '12a456' },
      { kind: 'target', target: 'h', token: TOKEN },
      { kind: 'tailcat', address: 'tcshort' },
      { kind: 'tailcat', address: TAILCAT, room_id: 'rm_a' },
      { kind: 'invite', room_id: 'rm_a' },
      { kind: 'invite', room_id: 'rm a', token: TOKEN },
      { kind: 'invite', room_id: 'rm_a', token: TOKEN, proxy_prefix: '/api/rooms' },
      { kind: 'invite', room_id: 'rm_a', token: TOKEN, proxy_prefix: 'https://evil.example' },
    ]) {
      expect(parseViewerJoin(raw)).toBeNull();
    }
  });
});

describe('isAllowedProxyPrefix', () => {
  test('accepts only this origin, the Tailcat tunnel and one remote host', () => {
    expect(isAllowedProxyPrefix('')).toBe(true);
    expect(isAllowedProxyPrefix('/api/tailcat/proxy')).toBe(true);
    expect(isAllowedProxyPrefix('/api/remote/https/studio.ts.net')).toBe(true);
    expect(isAllowedProxyPrefix('/api/remote/http/100.64.1.53:7443')).toBe(true);
    expect(isAllowedProxyPrefix('/api/remote/ftp/h')).toBe(false);
    expect(isAllowedProxyPrefix('/api/remote/https/h/extra')).toBe(false);
    expect(isAllowedProxyPrefix('/api/remote/https/u@h')).toBe(false);
    expect(isAllowedProxyPrefix('//evil.example')).toBe(false);
  });
});

describe('join identity', () => {
  test('a host is matched by name, whatever form the user typed', () => {
    expect(joinTargetHost('Studio.tailabc123.ts.net.')).toBe('studio.tailabc123.ts.net');
    expect(joinTargetHost('https://studio.tailabc123.ts.net:8443/x?y')).toBe(
      'studio.tailabc123.ts.net',
    );
    expect(joinTargetHost('100.64.1.53:7443')).toBe('100.64.1.53');
    expect(joinTargetHost('[fd7a:115c::1]:7443')).toBe('fd7a:115c::1');
    expect(joinTargetHost('bad host')).toBe('');
  });

  test('presence and lock keys never carry the PIN or invite token', () => {
    for (const join of JOINS) {
      for (const key of [joinPresenceTarget(join), joinClaimKey(join)]) {
        expect(key ?? '').not.toContain(PIN);
        expect(key ?? '').not.toContain(TOKEN);
      }
    }
    expect(joinPresenceTarget(JOINS[0] as WindowJoin)).toBe('studio.tailabc123.ts.net');
    expect(joinPresenceTarget(JOINS[3] as WindowJoin)).toBe(TAILCAT_PRESENCE_TARGET);
    expect(joinPresenceTarget(JOINS[5] as WindowJoin)).toBeUndefined();
    expect(joinClaimKey(JOINS[5] as WindowJoin)).toBe('join.room:rm_abc');
  });
});

describe('findOpenJoinSession', () => {
  const map: PresenceMap = {
    w1: presence({ windowId: 'w1', roomId: 'rm_abc' }),
    w2: presence({ windowId: 'w2', roomId: 'rm_ra', target: 'studio.tailabc123.ts.net' }),
    w3: presence({ windowId: 'w3', roomId: 'rm_tc', target: TAILCAT_PRESENCE_TARGET }),
  };

  test('an invite for a meeting already open focuses that window', () => {
    expect(findOpenJoinSession(map, JOINS[5] as WindowJoin, NOW)?.windowId).toBe('w1');
  });

  test('a host that already has a window is not joined again', () => {
    const join: WindowJoin = { kind: 'target', target: 'https://Studio.tailabc123.ts.net/' };
    expect(findOpenJoinSession(map, join, NOW)?.windowId).toBe('w2');
    expect(findOpenJoinSession(map, JOINS[1] as WindowJoin, NOW)).toBeUndefined();
  });

  test('a second Tailcat join finds the window holding the tunnel', () => {
    expect(findOpenJoinSession(map, JOINS[3] as WindowJoin, NOW)?.windowId).toBe('w3');
  });

  test('a host window or Remote Access window never stands in for a join', () => {
    const others: PresenceMap = {
      host: presence({ windowId: 'host', roomId: 'rm_abc', role: 'host', kind: 'room' }),
      ra: presence({
        windowId: 'ra',
        roomId: 'rm_ra',
        kind: 'remote',
        target: 'studio.tailabc123.ts.net',
      }),
    };
    // Joining your own meeting from this machine opens a guest window.
    expect(findOpenJoinSession(others, JOINS[5] as WindowJoin, NOW)).toBeUndefined();
    // A meeting on a computer you already control remotely is its own session.
    expect(findOpenJoinSession(others, JOINS[0] as WindowJoin, NOW)).toBeUndefined();
  });

  test('a join window still connecting is found by its host', () => {
    const connecting: PresenceMap = {
      w9: presence({
        windowId: 'w9',
        roomId: '',
        connecting: true,
        target: 'studio.tailabc123.ts.net',
      }),
    };
    expect(findOpenJoinSession(connecting, JOINS[0] as WindowJoin, NOW)?.windowId).toBe('w9');
  });

  test('every Tailcat join shares the one tunnel claim', () => {
    expect(joinClaimKey(JOINS[2] as WindowJoin)).toBe(TAILCAT_CLAIM_KEY);
    expect(joinClaimKey(JOINS[3] as WindowJoin)).toBe(TAILCAT_CLAIM_KEY);
  });

  test('a closed window (stale heartbeat) does not block a new join', () => {
    expect(findOpenJoinSession(map, JOINS[5] as WindowJoin, NOW + 60_000)).toBeUndefined();
  });
});
