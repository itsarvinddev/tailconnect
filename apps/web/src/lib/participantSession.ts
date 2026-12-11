import { getApiBasePath } from './remoteTarget';

// Per-participant credentials never appear in room presence or invitation links.
// Session storage preserves a tab's reconnects without sharing credentials
// with unrelated browser tabs.
const STORAGE_PREFIX = 'tailassist.participant.';
const ROOM_PATH_RE = /^\/api\/rooms\/([^/]+)\//;
const credentials = new Map<string, string>();
const canonical = (id: string) => (id.startsWith('p_share_') ? id.slice('p_share_'.length) : id);
const normalizeScope = (scope: string) => scope.trim().replace(/\/+$/, '');
const key = (scope: string, room: string, participant: string) =>
  `${STORAGE_PREFIX}${JSON.stringify([normalizeScope(scope), room, canonical(participant)])}`;

function matchesRoomScope(storageKey: string, scope: string, room: string): boolean {
  if (!storageKey.startsWith(STORAGE_PREFIX)) return false;
  try {
    const parsed = JSON.parse(storageKey.slice(STORAGE_PREFIX.length)) as unknown;
    return (
      Array.isArray(parsed) &&
      parsed.length === 3 &&
      parsed[0] === normalizeScope(scope) &&
      parsed[1] === room
    );
  } catch {
    return false;
  }
}

function extractRoomParticipant(path: string): { room: string; participantId: string } | null {
  try {
    const url = new URL(path, 'http://tailassist.invalid');
    const match = url.pathname.match(ROOM_PATH_RE);
    const id = url.searchParams.get('participant_id');
    if (!match || !id) return null;
    return { room: decodeURIComponent(match[1]), participantId: id };
  } catch {
    return null;
  }
}

export function rememberParticipantSession(result: unknown, scope = getApiBasePath()): void {
  if (!result || typeof result !== 'object') return;
  const value = result as {
    room_id?: string;
    participant?: { id?: string };
    session_token?: string;
  };
  if (
    typeof value.room_id !== 'string' ||
    typeof value.participant?.id !== 'string' ||
    typeof value.session_token !== 'string' ||
    !value.session_token
  )
    return;
  const entry = key(scope, value.room_id, value.participant.id);
  credentials.set(entry, value.session_token);
  try {
    window.sessionStorage.setItem(entry, value.session_token);
  } catch {
    /* Restricted storage. */
  }
}

export function participantSession(
  room: string,
  participant: string,
  scope = getApiBasePath(),
): string {
  const entry = key(scope, room, participant);
  if (credentials.has(entry)) return credentials.get(entry) || '';
  try {
    return window.sessionStorage.getItem(entry) || '';
  } catch {
    return '';
  }
}

export function clearParticipantSession(
  room: string,
  participant: string,
  scope = getApiBasePath(),
): void {
  const entry = key(scope, room, participant);
  credentials.delete(entry);
  try {
    window.sessionStorage.removeItem(entry);
  } catch {
    /* Restricted storage. */
  }
}

export function clearRoomParticipantSessions(room: string, scope = getApiBasePath()): void {
  for (const k of Array.from(credentials.keys())) {
    if (matchesRoomScope(k, scope, room)) {
      credentials.delete(k);
    }
  }
  try {
    const toRemove: string[] = [];
    for (let i = 0; i < window.sessionStorage.length; i++) {
      const k = window.sessionStorage.key(i);
      if (k && matchesRoomScope(k, scope, room)) {
        toRemove.push(k);
      }
    }
    for (const k of toRemove) {
      window.sessionStorage.removeItem(k);
    }
  } catch {
    /* Restricted storage. */
  }
}

export function participantSessionHeaders(
  path: string,
  scope = getApiBasePath(),
): Record<string, string> {
  const parsed = extractRoomParticipant(path);
  if (!parsed) return {};
  const token = participantSession(parsed.room, parsed.participantId, scope);
  return token ? { 'X-Participant-Session': token } : {};
}

export function withParticipantSession(path: string, scope = getApiBasePath()): string {
  const parsed = extractRoomParticipant(path);
  if (!parsed) return path;
  const url = new URL(path, 'http://tailassist.invalid');
  const token = participantSession(parsed.room, parsed.participantId, scope);
  if (token) url.searchParams.set('session_token', token);
  // Preserve absolute ws/http URLs used by native browser sockets.
  return /^[a-z][a-z\d+.-]*:/i.test(path) ? url.href : url.pathname + url.search + url.hash;
}
