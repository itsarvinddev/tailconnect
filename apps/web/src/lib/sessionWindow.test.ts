import { describe, expect, test } from 'bun:test';
import {
  applySessionMessage,
  buildWindowPresence,
  claimSessionRoom,
  decideSessionLaunch,
  findLiveRemoteSession,
  findLiveSession,
  focusThisWindow,
  getReportedWindowSession,
  holdWindowLock,
  isFocusForWindow,
  liveSessions,
  newWindowId,
  onWindowSessionReport,
  PRESENCE_STORAGE_KEY,
  PRESENCE_TTL_MS,
  parsePresence,
  parseSessionMessage,
  prunePresence,
  queryHeldWindowIds,
  readStoredPresence,
  remoteClaimKey,
  removeStoredPresence,
  reportWindowSession,
  type SessionPresence,
  WINDOW_LOCK_PREFIX,
  withHeldPresence,
  withoutLocalSessions,
  writeStoredPresence,
  yieldFocus,
} from './sessionWindow';

const NOW = 1_800_000_000_000;

function presence(over: Partial<SessionPresence> = {}): SessionPresence {
  return {
    windowId: 'w1',
    roomId: 'rm_abc',
    role: 'host',
    kind: 'room',
    label: 'Standup',
    micOn: true,
    camOn: false,
    sharing: true,
    at: NOW,
    ...over,
  };
}

function memoryStorage() {
  const data = new Map<string, string>();
  return {
    data,
    getItem: (k: string) => data.get(k) ?? null,
    setItem: (k: string, v: string) => void data.set(k, v),
    removeItem: (k: string) => void data.delete(k),
  };
}

describe('parsing', () => {
  test('accepts a well-formed presence and strips control characters', () => {
    const p = parsePresence({ ...presence(), label: ' Stand\u0007up ', extra: 'x' });
    expect(p).toEqual(presence());
  });

  test('rejects malformed presence', () => {
    expect(parsePresence(null)).toBeNull();
    expect(parsePresence({ ...presence(), roomId: '' })).toBeNull();
    expect(parsePresence({ ...presence(), roomId: 'a b' })).toBeNull();
    expect(parsePresence({ ...presence(), role: 'admin' })).toBeNull();
    expect(parsePresence({ ...presence(), at: 'now' })).toBeNull();
    expect(parsePresence({ ...presence(), at: Number.NaN })).toBeNull();
  });

  test('treats flags strictly and normalises the remote target', () => {
    const p = parsePresence({ ...presence(), micOn: 'yes', target: 'Laptop.tail1.ts.net.' });
    expect(p?.micOn).toBe(false);
    expect(p?.target).toBe('laptop.tail1.ts.net');
    expect(parsePresence({ ...presence(), target: 'http://x/' })?.target).toBeUndefined();
  });

  test('parses only known messages', () => {
    expect(parseSessionMessage({ type: 'focus-dashboard' })).toEqual({ type: 'focus-dashboard' });
    expect(parseSessionMessage({ type: 'focus-session', roomId: 'rm_1' })).toEqual({
      type: 'focus-session',
      roomId: 'rm_1',
    });
    expect(parseSessionMessage({ type: 'focus-session' })).toBeNull();
    expect(parseSessionMessage({ type: 'eval', code: 'x' })).toBeNull();
    expect(parseSessionMessage('focus-dashboard')).toBeNull();
    expect(parseSessionMessage({ type: 'presence', presence: { roomId: 'x' } })).toBeNull();
  });
});

describe('presence map', () => {
  test('tracks heartbeats, drops ended and stale windows', () => {
    let map = applySessionMessage({}, { type: 'presence', presence: presence() }, NOW);
    expect(liveSessions(map, NOW)).toHaveLength(1);
    // An older heartbeat never overwrites a newer one.
    map = applySessionMessage(
      map,
      { type: 'presence', presence: presence({ at: NOW - 1000, micOn: false }) },
      NOW,
    );
    expect(map.w1?.micOn).toBe(true);
    expect(findLiveSession(map, 'rm_abc', NOW)?.windowId).toBe('w1');
    expect(findLiveSession(map, 'rm_abc', NOW + PRESENCE_TTL_MS)).toBeUndefined();
    expect(prunePresence(map, NOW + PRESENCE_TTL_MS)).toEqual({});
    map = applySessionMessage(map, { type: 'ended', windowId: 'w1', roomId: 'rm_abc' }, NOW);
    expect(map).toEqual({});
  });

  test('finds a Remote Access window by peer', () => {
    const map = {
      w2: presence({
        windowId: 'w2',
        role: 'viewer',
        kind: 'remote',
        target: 'laptop.tail1.ts.net',
      }),
    };
    expect(findLiveRemoteSession(map, 'Laptop.tail1.ts.net.', NOW)?.windowId).toBe('w2');
    expect(findLiveRemoteSession(map, 'desk.tail1.ts.net', NOW)).toBeUndefined();
    expect(findLiveRemoteSession(map, '', NOW)).toBeUndefined();
  });

  test("ignores this window's own sessions", () => {
    const mine = newWindowId();
    const map = { [mine]: presence({ windowId: mine }), w9: presence({ windowId: 'w9' }) };
    expect(Object.keys(withoutLocalSessions(map))).toEqual(['w9']);
  });
});

describe('launch decision', () => {
  test('focuses an open window instead of opening a duplicate', () => {
    const existing = presence();
    expect(
      decideSessionLaunch({ onLoopbackOrigin: true, inSessionWindow: false, existing }),
    ).toEqual({ kind: 'focus-existing', presence: existing });
  });

  test('opens a dedicated window only from the local dashboard', () => {
    const base = { existing: undefined };
    expect(
      decideSessionLaunch({ ...base, onLoopbackOrigin: true, inSessionWindow: false }).kind,
    ).toBe('new-window');
    expect(
      decideSessionLaunch({ ...base, onLoopbackOrigin: false, inSessionWindow: false }).kind,
    ).toBe('in-window');
    expect(
      decideSessionLaunch({ ...base, onLoopbackOrigin: true, inSessionWindow: true }).kind,
    ).toBe('in-window');
  });
});

describe('storage mirror', () => {
  test('writes, reads and removes presence without secrets', () => {
    const storage = memoryStorage();
    writeStoredPresence(presence(), NOW, storage);
    const raw = storage.data.get(PRESENCE_STORAGE_KEY) ?? '';
    expect(raw).not.toContain('token');
    expect(Object.keys(JSON.parse(raw))).toEqual(['w1']);
    expect(readStoredPresence(NOW, storage).w1?.label).toBe('Standup');
    expect(readStoredPresence(NOW + PRESENCE_TTL_MS, storage)).toEqual({});
    removeStoredPresence('w1', NOW, storage);
    expect(storage.data.has(PRESENCE_STORAGE_KEY)).toBe(false);
  });

  test('survives corrupt or hostile storage', () => {
    const storage = memoryStorage();
    storage.data.set(PRESENCE_STORAGE_KEY, '{not json');
    expect(readStoredPresence(NOW, storage)).toEqual({});
    storage.data.set(PRESENCE_STORAGE_KEY, JSON.stringify({ a: { roomId: '<script>' } }));
    expect(readStoredPresence(NOW, storage)).toEqual({});
    expect(readStoredPresence(NOW, null)).toEqual({});
  });
});

describe('native focus bridge', () => {
  test('asks the Mac and Windows shells, then the browser', () => {
    const calls: unknown[] = [];
    const win = {
      webkit: {
        messageHandlers: {
          tailassistWindow: { postMessage: (m: unknown) => calls.push(['mac', m]) },
        },
      },
      chrome: { webview: { postMessage: (m: unknown) => calls.push(['win', m]) } },
      focus: () => calls.push('focus'),
    } as unknown as Window;
    focusThisWindow(win);
    yieldFocus(win);
    expect(calls).toEqual([
      ['mac', { action: 'focus' }],
      ['win', { tailassistWindow: 'focus' }],
      'focus',
      ['win', { tailassistWindow: 'yield' }],
    ]);
  });

  test('does not throw without any bridge', () => {
    expect(() => focusThisWindow({ focus: () => {} } as unknown as Window)).not.toThrow();
    expect(() => yieldFocus({} as unknown as Window)).not.toThrow();
  });
});

describe('one window per room', () => {
  function fakeLocks() {
    const held = new Set<string>();
    return {
      request: async (
        name: string,
        _opts: { ifAvailable: boolean },
        cb: (lock: unknown) => Promise<void> | void,
      ) => {
        if (held.has(name)) return cb(null);
        held.add(name);
        await cb({ name });
        held.delete(name);
      },
    };
  }

  test('a second window for the same room is told it is a duplicate', async () => {
    const locks = fakeLocks();
    const first = claimSessionRoom('rm_1', locks);
    expect(await first.held).toBe(true);
    const second = claimSessionRoom('rm_1', locks);
    expect(await second.held).toBe(false);
    expect(await claimSessionRoom('rm_2', locks).held).toBe(true);
    first.release();
    await Promise.resolve();
    await Promise.resolve();
    expect(await claimSessionRoom('rm_1', locks).held).toBe(true);
  });

  test('without Web Locks the window proceeds', async () => {
    expect(await claimSessionRoom('rm_1', undefined).held).toBe(true);
  });
});

describe('session kinds', () => {
  const map = {
    host: presence({ windowId: 'host', roomId: 'rm_1', role: 'host', kind: 'room' }),
    guest: presence({ windowId: 'guest', roomId: 'rm_1', role: 'viewer', kind: 'join' }),
    remote: presence({
      windowId: 'remote',
      roomId: 'rm_ra',
      role: 'viewer',
      kind: 'remote',
      target: 'studio.tail1.ts.net',
    }),
    meeting: presence({
      windowId: 'meeting',
      roomId: 'rm_m',
      role: 'viewer',
      kind: 'join',
      target: 'studio.tail1.ts.net',
    }),
  };

  test("a host room and this machine's own guest join of it stay apart", () => {
    expect(findLiveSession(map, 'rm_1', NOW)?.windowId).toBe('host');
    expect(findLiveSession(map, 'rm_1', NOW, 'join')?.windowId).toBe('guest');
    const onlyGuest = { guest: map.guest };
    // The dashboard keeps its host socket and opens a host window: no host window runs.
    expect(findLiveSession(onlyGuest, 'rm_1', NOW)).toBeUndefined();
  });

  test('Remote Access and a meeting on the same computer stay apart', () => {
    expect(findLiveRemoteSession(map, 'studio.tail1.ts.net', NOW)?.windowId).toBe('remote');
    expect(findLiveRemoteSession(map, 'studio.tail1.ts.net', NOW, 'join')?.windowId).toBe(
      'meeting',
    );
    expect(findLiveRemoteSession({ meeting: map.meeting }, 'studio.tail1.ts.net', NOW)).toBe(
      undefined,
    );
  });

  test('older records without a kind get one from their role', () => {
    const { kind: _k, ...legacy } = presence({ role: 'viewer' });
    expect(parsePresence(legacy)?.kind).toBe('join');
    const { kind: _h, ...legacyHost } = presence();
    expect(parsePresence(legacyHost)?.kind).toBe('room');
  });

  test('Remote Access claims the computer under its own key', () => {
    expect(remoteClaimKey('Studio.tail1.ts.net.')).toBe('direct.host:studio.tail1.ts.net');
    expect(remoteClaimKey('100.64.1.53')).toBe('direct.host:100.64.1.53');
    expect(remoteClaimKey('')).toBeUndefined();
    expect(remoteClaimKey('http://x/')).toBeUndefined();
  });
});

describe('connecting windows', () => {
  test('a connecting window may announce itself before it has a room', () => {
    const p = parsePresence({ ...presence(), roomId: '', connecting: true, kind: 'remote' });
    expect(p?.roomId).toBe('');
    expect(p?.connecting).toBe(true);
    // Only while connecting.
    expect(parsePresence({ ...presence(), roomId: '' })).toBeNull();
    expect(parseSessionMessage({ type: 'ended', windowId: 'w1', roomId: '' })).toEqual({
      type: 'ended',
      windowId: 'w1',
      roomId: '',
    });
  });

  test('presence is connecting until the session view reports, then live', () => {
    const ctx = {
      dedicated: true,
      role: 'viewer' as const,
      kind: 'remote' as const,
      label: 'Studio',
      target: 'Studio.tail1.ts.net',
    };
    const first = buildWindowPresence('w7', ctx, null, NOW);
    expect(first).toMatchObject({
      windowId: 'w7',
      roomId: '',
      kind: 'remote',
      connecting: true,
      remote: true,
      target: 'studio.tail1.ts.net',
      micOn: false,
      sharing: false,
    });
    expect(parsePresence(first)).toEqual(first);
    const live = buildWindowPresence(
      'w7',
      ctx,
      { roomId: 'rm_ra', remote: true, micOn: true, camOn: false, sharing: false },
      NOW,
    );
    expect(live.connecting).toBeUndefined();
    expect(live).toMatchObject({ roomId: 'rm_ra', micOn: true });
  });

  test('a host window knows its room while it connects', () => {
    const ctx = { dedicated: true, role: 'host' as const, label: 'Standup', roomId: 'rm_1' };
    expect(buildWindowPresence('w8', ctx, null, NOW)).toMatchObject({
      roomId: 'rm_1',
      kind: 'room',
      connecting: true,
    });
    // So the dashboard leaves the room's host socket to it straight away.
    expect(
      findLiveSession({ w8: buildWindowPresence('w8', ctx, null, NOW) }, 'rm_1', NOW)?.windowId,
    ).toBe('w8');
  });

  test('the session view report notifies only on change', () => {
    let calls = 0;
    const off = onWindowSessionReport(() => {
      calls += 1;
    });
    const state = { roomId: 'rm_1', remote: false, micOn: true, camOn: false, sharing: false };
    reportWindowSession(state);
    reportWindowSession({ ...state });
    reportWindowSession({ ...state, sharing: true });
    expect(calls).toBe(2);
    expect(getReportedWindowSession()?.sharing).toBe(true);
    reportWindowSession(null);
    off();
    expect(calls).toBe(3);
  });
});

describe('focus and share requests', () => {
  test('focus goes to one window by id, or to a host room', () => {
    const byWindow = parseSessionMessage({ type: 'focus-session', roomId: '', windowId: 'w2' });
    expect(byWindow).toEqual({ type: 'focus-session', roomId: '', windowId: 'w2' });
    if (byWindow?.type !== 'focus-session') throw new Error('expected focus');
    expect(isFocusForWindow(byWindow, { windowId: 'w2', roomId: '', kind: 'remote' })).toBe(true);
    expect(isFocusForWindow(byWindow, { windowId: 'w3', roomId: 'rm_1', kind: 'room' })).toBe(
      false,
    );
    const byRoom = { type: 'focus-session' as const, roomId: 'rm_1' };
    expect(isFocusForWindow(byRoom, { windowId: 'w3', roomId: 'rm_1', kind: 'room' })).toBe(true);
    // A guest window in the same room is not the host window.
    expect(isFocusForWindow(byRoom, { windowId: 'w4', roomId: 'rm_1', kind: 'join' })).toBe(false);
    expect(parseSessionMessage({ type: 'focus-session', roomId: '' })).toBeNull();
  });

  test('a share request names one room and one participant', () => {
    expect(
      parseSessionMessage({ type: 'share-for-control', roomId: 'rm_1', participantId: 'p_1' }),
    ).toEqual({ type: 'share-for-control', roomId: 'rm_1', participantId: 'p_1' });
    expect(parseSessionMessage({ type: 'share-for-control', roomId: 'rm_1' })).toBeNull();
    expect(
      parseSessionMessage({ type: 'share-for-control', roomId: 'a b', participantId: 'p_1' }),
    ).toBeNull();
  });
});

describe('liveness under timer throttling', () => {
  function queryableLocks() {
    const held = new Set<string>();
    return {
      held,
      request: async (
        name: string,
        _opts: { ifAvailable: boolean },
        cb: (lock: unknown) => Promise<void> | void,
      ) => {
        held.add(name);
        await cb({ name });
        held.delete(name);
      },
      query: async () => ({ held: [...held].map((name) => ({ name })) }),
    };
  }

  test('a minimized window with a late heartbeat stays live while its lock is held', async () => {
    const locks = queryableLocks();
    const release = holdWindowLock('w1', locks);
    await Promise.resolve();
    expect(locks.held.has(`${WINDOW_LOCK_PREFIX}w1`)).toBe(true);
    const ids = await queryHeldWindowIds(locks);
    expect(ids).toEqual(new Set(['w1']));

    const late = NOW + PRESENCE_TTL_MS * 4;
    const map = { w1: presence(), w2: presence({ windowId: 'w2', roomId: 'rm_2' }) };
    const kept = withHeldPresence(map, ids, late);
    expect(findLiveSession(kept, 'rm_abc', late)?.windowId).toBe('w1');
    // A window without a held lock still ages out.
    expect(findLiveSession(kept, 'rm_2', late)).toBeUndefined();

    release();
    await Promise.resolve();
    await Promise.resolve();
    expect(await queryHeldWindowIds(locks)).toEqual(new Set());
  });

  test('without lock queries the heartbeat alone decides', async () => {
    expect(await queryHeldWindowIds(undefined)).toBeNull();
    const map = { w1: presence() };
    expect(withHeldPresence(map, null, NOW + PRESENCE_TTL_MS)).toBe(map);
  });
});
