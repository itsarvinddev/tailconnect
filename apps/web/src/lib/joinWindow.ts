import {
  findLiveRemoteSession,
  findLiveSession,
  normalizeTarget,
  type PresenceMap,
  type SessionPresence,
} from './sessionWindow';

export type WindowJoin =
  | { kind: 'target'; target: string; pin?: string }
  | {
      kind: 'tailcat';
      address: string;
      pin?: string;
      roomId?: string;
      token?: string;
      hostLabel?: string;
    }
  | {
      kind: 'invite';
      proxyPrefix: string;
      roomId: string;
      token: string;
      pin?: string;
      displayName?: string;
      hostLabel?: string;
    };

export interface ViewerJoinWire {
  kind: WindowJoin['kind'];
  target?: string;
  address?: string;
  proxy_prefix?: string;
  room_id?: string;
  token?: string;
  pin?: string;
  display_name?: string;
  host_label?: string;
}

const ID_PATTERN = /^[A-Za-z0-9_.:-]{1,128}$/;
const TOKEN_PATTERN = /^[A-Za-z0-9_.~-]{1,512}$/;
const PIN_PATTERN = /^\d{6}$/;
const TAILCAT_PATTERN = /^tc[A-Za-z0-9_-]{20,256}$/;
const HOST_PATTERN = /^[A-Za-z0-9.:-]{1,253}$/;
const MAX_TEXT = 128;
const TAILCAT_PROXY_PREFIX = '/api/tailcat/proxy';

export const TAILCAT_PRESENCE_TARGET = 'tailcat.invalid';

export const TAILCAT_CLAIM_KEY = 'join.tailcat';

export function cleanJoinPin(pin: string | undefined): string | undefined {
  const digits = (pin ?? '').replace(/\D/g, '');
  return digits.length === 6 ? digits : undefined;
}

function cleanText(raw: unknown): string | undefined {
  if (typeof raw !== 'string') return undefined;
  let out = '';
  for (const ch of raw.trim()) {
    const code = ch.codePointAt(0) ?? 0;
    if (code < 0x20 || (code >= 0x7f && code < 0xa0) || ch === '�') continue;
    out += ch;
    if (out.length >= MAX_TEXT) break;
  }
  return out.trim() || undefined;
}

export function isAllowedProxyPrefix(prefix: string): boolean {
  if (prefix === '' || prefix === TAILCAT_PROXY_PREFIX) return true;
  const match = prefix.match(/^\/api\/remote\/(https?)\/([^/\\@?#\s]+)$/);
  return Boolean(match);
}

export function joinTargetHost(target: string): string {
  let raw = target.trim();
  if (/^[a-z][a-z0-9+.-]*:\/\//i.test(raw)) {
    try {
      raw = new URL(raw).hostname;
    } catch {
      return '';
    }
  } else {
    raw = raw.split(/[/?#]/)[0] ?? '';
    const bracketed = raw.match(/^\[([^\]]+)\](?::\d+)?$/);
    if (bracketed) raw = bracketed[1] ?? '';
    else if ((raw.match(/:/g) ?? []).length === 1) raw = raw.split(':')[0] ?? '';
  }
  raw = raw.replace(/^\[|\]$/g, '');
  const host = normalizeTarget(raw);
  return HOST_PATTERN.test(host) ? host : '';
}

export function joinPresenceTarget(join: WindowJoin): string | undefined {
  if (join.kind === 'tailcat') return TAILCAT_PRESENCE_TARGET;
  if (join.kind === 'target') return joinTargetHost(join.target) || undefined;
  return undefined;
}

export function joinClaimKey(join: WindowJoin): string | undefined {
  if (join.kind === 'invite') return `join.room:${join.roomId}`.slice(0, 128);
  if (join.kind === 'tailcat') return TAILCAT_CLAIM_KEY;
  const host = joinTargetHost(join.target);
  const key = host ? `join.host:${host}` : '';
  return key && ID_PATTERN.test(key) ? key : undefined;
}

export function findOpenJoinSession(
  map: PresenceMap,
  join: WindowJoin,
  now: number,
): SessionPresence | undefined {
  const roomId = join.kind === 'target' ? undefined : join.roomId;
  const byRoom = roomId ? findLiveSession(map, roomId, now, 'join') : undefined;
  if (byRoom) return byRoom;
  const target = joinPresenceTarget(join);
  return target ? findLiveRemoteSession(map, target, now, 'join') : undefined;
}

export function toViewerJoinWire(join: WindowJoin): ViewerJoinWire {
  const pin = cleanJoinPin(join.pin);
  switch (join.kind) {
    case 'target':
      return { kind: 'target', target: join.target.trim(), ...(pin ? { pin } : {}) };
    case 'tailcat': {
      const invite = join.roomId && join.token ? { room_id: join.roomId, token: join.token } : {};
      const hostLabel = cleanText(join.hostLabel);
      return {
        kind: 'tailcat',
        address: join.address.trim(),
        ...invite,
        ...(pin ? { pin } : {}),
        ...(hostLabel ? { host_label: hostLabel } : {}),
      };
    }
    case 'invite': {
      const displayName = cleanText(join.displayName);
      const hostLabel = cleanText(join.hostLabel);
      return {
        kind: 'invite',
        proxy_prefix: join.proxyPrefix,
        room_id: join.roomId,
        token: join.token,
        ...(pin ? { pin } : {}),
        ...(displayName ? { display_name: displayName } : {}),
        ...(hostLabel ? { host_label: hostLabel } : {}),
      };
    }
  }
}

export function parseViewerJoin(raw: unknown): WindowJoin | null {
  if (!raw || typeof raw !== 'object') return null;
  const r = raw as Record<string, unknown>;
  const str = (v: unknown) => (typeof v === 'string' ? v.trim() : '');
  const pinRaw = str(r.pin);
  if (pinRaw && !PIN_PATTERN.test(pinRaw)) return null;
  const pin = pinRaw || undefined;
  const roomId = str(r.room_id);
  const token = str(r.token);
  if ((roomId && !ID_PATTERN.test(roomId)) || (token && !TOKEN_PATTERN.test(token))) return null;
  const hostLabel = cleanText(r.host_label);
  switch (r.kind) {
    case 'target': {
      const target = str(r.target);
      if (!target || target.length > 512 || /[\s\p{Cc}]/u.test(target)) return null;
      if (roomId || token) return null;
      return { kind: 'target', target, ...(pin ? { pin } : {}) };
    }
    case 'tailcat': {
      const address = str(r.address);
      if (!TAILCAT_PATTERN.test(address) || Boolean(roomId) !== Boolean(token)) return null;
      return {
        kind: 'tailcat',
        address,
        ...(roomId ? { roomId, token } : {}),
        ...(pin ? { pin } : {}),
        ...(hostLabel ? { hostLabel } : {}),
      };
    }
    case 'invite': {
      const proxyPrefix = typeof r.proxy_prefix === 'string' ? r.proxy_prefix.trim() : '';
      if (!roomId || !token || !isAllowedProxyPrefix(proxyPrefix)) return null;
      const displayName = cleanText(r.display_name);
      return {
        kind: 'invite',
        proxyPrefix,
        roomId,
        token,
        ...(pin ? { pin } : {}),
        ...(displayName ? { displayName } : {}),
        ...(hostLabel ? { hostLabel } : {}),
      };
    }
    default:
      return null;
  }
}
