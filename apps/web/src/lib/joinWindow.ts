/**
 * Meeting joins that run in their own desktop window.
 *
 * The local dashboard does not join a meeting itself when the desktop shell
 * can open a window: it hands the join (host, PIN, invite token) to the shell
 * through the server's one-time, in-memory viewer ticket, and the new window
 * performs the join. Only one participant is ever created, and the join data
 * never appears in a URL, browser storage or the session BroadcastChannel.
 */

import {
  findLiveRemoteSession,
  findLiveSession,
  normalizeTarget,
  type PresenceMap,
  type SessionPresence,
} from './sessionWindow';

export type WindowJoin =
  /** A TailConnect host by name, IP or URL, with an optional meeting PIN. */
  | { kind: 'target'; target: string; pin?: string }
  /** A Tailcat address, with an optional PIN or room invite. */
  | {
      kind: 'tailcat';
      address: string;
      pin?: string;
      roomId?: string;
      token?: string;
      hostLabel?: string;
    }
  /** A room invite link already resolved to a local proxy prefix ('' = this origin). */
  | {
      kind: 'invite';
      proxyPrefix: string;
      roomId: string;
      token: string;
      pin?: string;
      displayName?: string;
      hostLabel?: string;
    };

/** The join as the viewer-window API carries it. */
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

/**
 * Presence target a Tailcat window announces. The local agent holds one
 * Tailcat tunnel at a time, so a second Tailcat join focuses the open window
 * instead of replacing the tunnel under it. `.invalid` never names a real host.
 */
export const TAILCAT_PRESENCE_TARGET = 'tailcat.invalid';

/**
 * The Web Lock every window holds while it owns the agent's one Tailcat
 * tunnel, whether it joined in a dedicated window or in place. A window that
 * cannot take it must not connect (that would replace the tunnel under the
 * other window) and must not disconnect it.
 */
export const TAILCAT_CLAIM_KEY = 'join.tailcat';

/** A six-digit PIN, or undefined for anything else (the join then knocks). */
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

/** Accepts this origin, the Tailcat tunnel or exactly /api/remote/{http|https}/{host[:port]}. */
export function isAllowedProxyPrefix(prefix: string): boolean {
  if (prefix === '' || prefix === TAILCAT_PROXY_PREFIX) return true;
  const match = prefix.match(/^\/api\/remote\/(https?)\/([^/\\@?#\s]+)$/);
  return Boolean(match);
}

/** The bare host a target names, normalized, or '' when there is none. */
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

/** The presence target a join window announces, if it has one. */
export function joinPresenceTarget(join: WindowJoin): string | undefined {
  if (join.kind === 'tailcat') return TAILCAT_PRESENCE_TARGET;
  if (join.kind === 'target') return joinTargetHost(join.target) || undefined;
  return undefined;
}

/**
 * The Web Lock key that keeps two windows from running the same join, in the
 * shape claimSessionRoom accepts. Undefined when the join names nothing stable.
 */
export function joinClaimKey(join: WindowJoin): string | undefined {
  if (join.kind === 'invite') return `join.room:${join.roomId}`.slice(0, 128);
  if (join.kind === 'tailcat') return TAILCAT_CLAIM_KEY;
  const host = joinTargetHost(join.target);
  const key = host ? `join.host:${host}` : '';
  return key && ID_PATTERN.test(key) ? key : undefined;
}

/**
 * A live join window that already runs this join (same room, host or Tailcat
 * tunnel). Only meeting-join windows count: this machine's own host window for
 * the room, or a Remote Access window to the same computer, is a different
 * session and never stands in for a join.
 */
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

/** Validates a join from a ticket exchange; anything malformed is refused. */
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
