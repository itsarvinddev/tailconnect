import { describe, expect, it } from 'bun:test';
import {
  clearParticipantSession,
  clearRoomParticipantSessions,
  participantSession,
  participantSessionHeaders,
  rememberParticipantSession,
  withParticipantSession,
} from './participantSession';

function createMemoryStorage(): Storage {
  const map = new Map<string, string>();
  return {
    get length() {
      return map.size;
    },
    clear: () => map.clear(),
    getItem: (k: string) => map.get(k) ?? null,
    key: (i: number) => Array.from(map.keys())[i] ?? null,
    removeItem: (k: string) => {
      map.delete(k);
    },
    setItem: (k: string, v: string) => {
      map.set(k, v);
    },
  };
}

describe('participant session credentials', () => {
  it('keeps invitation secrets separate and authenticates owner screen publishers', () => {
    rememberParticipantSession({
      room_id: 'rm_private',
      participant: { id: 'p_alice' },
      session_token: 'secret-alice',
    });
    expect(participantSession('rm_private', 'p_bob')).toBe('');
    expect(participantSession('rm_other', 'p_alice')).toBe('');
    expect(participantSession('rm_private', 'p_share_p_alice')).toBe('secret-alice');
    expect(
      participantSessionHeaders('/api/rooms/rm_private/chat?participant_id=p_alice&token=invite'),
    ).toEqual({ 'X-Participant-Session': 'secret-alice' });
    expect(participantSessionHeaders('/api/health')).toEqual({});
    // Anchored regex ignores paths where /api/rooms/ is not at the start.
    expect(
      participantSessionHeaders('/other/api/rooms/rm_private/chat?participant_id=p_alice'),
    ).toEqual({});
    expect(withParticipantSession('/other/api/rooms/rm_private/ws?participant_id=p_alice')).toBe(
      '/other/api/rooms/rm_private/ws?participant_id=p_alice',
    );

    const path = withParticipantSession(
      '/api/rooms/rm_private/ws?participant_id=p_alice&token=invitation',
    );
    const parsed = new URL(path, 'https://host.example');
    expect(parsed.searchParams.get('token')).toBe('invitation');
    expect(parsed.searchParams.get('session_token')).toBe('secret-alice');
    expect(withParticipantSession('/api/health')).toBe('/api/health');
    clearRoomParticipantSessions('rm_private');
  });

  it('preserves absolute websocket URL scheme and ignores presence-only payloads', () => {
    rememberParticipantSession({
      room_id: 'rm_ws',
      participant: { id: 'p_alice' },
      session_token: 'secret-ws',
    });
    rememberParticipantSession({ room_id: 'rm_ws', participant: { id: 'p_alice' } });
    const url = withParticipantSession(
      'wss://host.example/api/rooms/rm_ws/ws?participant_id=p_alice',
    );
    expect(url.startsWith('wss://host.example/')).toBe(true);
    expect(new URL(url).searchParams.get('session_token')).toBe('secret-ws');
    clearRoomParticipantSessions('rm_ws');
  });

  it('normalizes trailing slashes in scope and isolates identical IDs across proxied hosts', () => {
    const a = '/api/remote/https/host-a.example/';
    const b = '/api/remote/https/host-b.example';
    rememberParticipantSession(
      { room_id: 'room', participant: { id: 'p_controller' }, session_token: 'host-a-secret' },
      a,
    );
    expect(participantSession('room', 'p_controller', '/api/remote/https/host-a.example')).toBe(
      'host-a-secret',
    );
    expect(participantSession('room', 'p_controller', b)).toBe('');
    const path = '/api/rooms/room/ws?participant_id=p_controller&token=invite';
    expect(withParticipantSession(path, b)).not.toContain('host-a-secret');
    expect(participantSessionHeaders(path, b)).toEqual({});
    rememberParticipantSession(
      { room_id: 'room', participant: { id: 'p_controller' }, session_token: 'host-b-secret' },
      b,
    );
    expect(participantSession('room', 'p_controller', a)).toBe('host-a-secret');
    expect(participantSession('room', 'p_share_p_controller', b)).toBe('host-b-secret');
    expect(participantSessionHeaders(path, '/api/remote/https/host-a.example///')).toEqual({
      'X-Participant-Session': 'host-a-secret',
    });
    clearRoomParticipantSessions('room', a);
    clearRoomParticipantSessions('room', b);
  });

  it('evicts single participant and whole room credentials from memory and sessionStorage', () => {
    const originalWindow = (globalThis as { window?: unknown }).window;
    const storage = createMemoryStorage();
    (globalThis as { window: unknown }).window = { sessionStorage: storage };
    try {
      const scope = '/api/remote/https/evict.example';
      rememberParticipantSession(
        { room_id: 'rm_evict', participant: { id: 'p_one' }, session_token: 'tok-one' },
        scope,
      );
      rememberParticipantSession(
        { room_id: 'rm_evict', participant: { id: 'p_two' }, session_token: 'tok-two' },
        scope,
      );
      rememberParticipantSession(
        { room_id: 'rm_keep', participant: { id: 'p_one' }, session_token: 'tok-keep' },
        scope,
      );
      expect(storage.length).toBe(3);

      clearParticipantSession('rm_evict', 'p_share_p_one', `${scope}/`);
      expect(participantSession('rm_evict', 'p_one', scope)).toBe('');
      expect(participantSession('rm_evict', 'p_two', scope)).toBe('tok-two');
      expect(storage.length).toBe(2);

      clearRoomParticipantSessions('rm_evict', scope);
      expect(participantSession('rm_evict', 'p_two', scope)).toBe('');
      expect(participantSession('rm_keep', 'p_one', scope)).toBe('tok-keep');
      expect(storage.length).toBe(1);

      clearRoomParticipantSessions('rm_keep', scope);
      expect(storage.length).toBe(0);
    } finally {
      (globalThis as { window?: unknown }).window = originalWindow;
    }
  });
});
