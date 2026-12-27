export const SESSION_CHANNEL = 'tailconnect.session-window.v1';
export const PRESENCE_STORAGE_KEY = 'tailconnect.session-presence.v1';
export const HEARTBEAT_MS = 2000;
export const PRESENCE_TTL_MS = 6500;

const ID_PATTERN = /^[A-Za-z0-9_.:-]{1,128}$/;
const MAX_LABEL = 128;
const TARGET_PATTERN = /^[A-Za-z0-9.:-]{1,253}$/;

export function normalizeTarget(target: string): string {
  return target.trim().replace(/\.$/, '').toLowerCase();
}

export type SessionWindowRole = 'host' | 'viewer';

export type SessionKind = 'room' | 'remote' | 'join';

export interface SessionPresence {
  windowId: string;
  roomId: string;
  role: SessionWindowRole;
  kind: SessionKind;
  connecting?: boolean;
  label: string;
  target?: string;
  remote?: boolean;
  micOn: boolean;
  camOn: boolean;
  sharing: boolean;
  at: number;
}

export type SessionMessage =
  | { type: 'presence'; presence: SessionPresence }
  | { type: 'ended'; windowId: string; roomId: string }
  | { type: 'focus-session'; roomId: string; windowId?: string }
  | { type: 'focus-dashboard' }
  | { type: 'share-for-control'; roomId: string; participantId: string };

function cleanLabel(raw: unknown): string {
  if (typeof raw !== 'string') return '';
  let out = '';
  for (const ch of raw.trim()) {
    const code = ch.codePointAt(0) ?? 0;
    if (code < 0x20 || (code >= 0x7f && code < 0xa0)) continue;
    out += ch;
    if (out.length >= MAX_LABEL) break;
  }
  return out.trim();
}

function isId(value: unknown): value is string {
  return typeof value === 'string' && ID_PATTERN.test(value);
}

function parseKind(raw: unknown, role: SessionWindowRole): SessionKind {
  if (raw === 'room' || raw === 'remote' || raw === 'join') return raw;
  return role === 'host' ? 'room' : 'join';
}

export function parsePresence(raw: unknown): SessionPresence | null {
  if (!raw || typeof raw !== 'object') return null;
  const r = raw as Record<string, unknown>;
  if (!isId(r.windowId)) return null;
  if (r.role !== 'host' && r.role !== 'viewer') return null;
  if (typeof r.at !== 'number' || !Number.isFinite(r.at)) return null;
  const connecting = r.connecting === true;
  if (!isId(r.roomId) && !(connecting && r.roomId === '')) return null;
  const target =
    typeof r.target === 'string' && TARGET_PATTERN.test(r.target)
      ? normalizeTarget(r.target)
      : undefined;
  return {
    windowId: r.windowId,
    roomId: r.roomId as string,
    role: r.role,
    kind: parseKind(r.kind, r.role),
    ...(connecting ? { connecting: true } : {}),
    ...(r.remote === true ? { remote: true } : {}),
    label: cleanLabel(r.label),
    ...(target ? { target } : {}),
    micOn: r.micOn === true,
    camOn: r.camOn === true,
    sharing: r.sharing === true,
    at: r.at,
  };
}

export function parseSessionMessage(raw: unknown): SessionMessage | null {
  if (!raw || typeof raw !== 'object') return null;
  const r = raw as Record<string, unknown>;
  switch (r.type) {
    case 'presence': {
      const presence = parsePresence(r.presence);
      return presence ? { type: 'presence', presence } : null;
    }
    case 'ended':
      return isId(r.windowId) && (r.roomId === '' || isId(r.roomId))
        ? { type: 'ended', windowId: r.windowId, roomId: r.roomId as string }
        : null;
    case 'focus-session': {
      const roomId = r.roomId === '' || r.roomId === undefined ? '' : r.roomId;
      if (roomId !== '' && !isId(roomId)) return null;
      const windowId = isId(r.windowId) ? r.windowId : undefined;
      if (!roomId && !windowId) return null;
      return { type: 'focus-session', roomId, ...(windowId ? { windowId } : {}) };
    }
    case 'focus-dashboard':
      return { type: 'focus-dashboard' };
    case 'share-for-control':
      return isId(r.roomId) && isId(r.participantId)
        ? { type: 'share-for-control', roomId: r.roomId, participantId: r.participantId }
        : null;
    default:
      return null;
  }
}

export function isPresenceLive(p: SessionPresence, now: number): boolean {
  return now - p.at < PRESENCE_TTL_MS && p.at - now < PRESENCE_TTL_MS;
}

export type PresenceMap = Record<string, SessionPresence>;

export function applySessionMessage(
  map: PresenceMap,
  msg: SessionMessage,
  now: number,
): PresenceMap {
  const next: PresenceMap = {};
  for (const [id, p] of Object.entries(map)) {
    if (isPresenceLive(p, now)) next[id] = p;
  }
  if (msg.type === 'presence' && isPresenceLive(msg.presence, now)) {
    const prev = next[msg.presence.windowId];
    if (!prev || prev.at <= msg.presence.at) next[msg.presence.windowId] = msg.presence;
  } else if (msg.type === 'ended') {
    delete next[msg.windowId];
  }
  return next;
}

export function prunePresence(map: PresenceMap, now: number): PresenceMap {
  const next: PresenceMap = {};
  let changed = false;
  for (const [id, p] of Object.entries(map)) {
    if (isPresenceLive(p, now)) next[id] = p;
    else changed = true;
  }
  return changed ? next : map;
}

export function findLiveSession(
  map: PresenceMap,
  roomId: string,
  now: number,
  kind: SessionKind = 'room',
): SessionPresence | undefined {
  if (!roomId) return undefined;
  return Object.values(map)
    .filter((p) => p.kind === kind && p.roomId === roomId && isPresenceLive(p, now))
    .sort((a, b) => b.at - a.at)[0];
}

export function findLiveRemoteSession(
  map: PresenceMap,
  target: string,
  now: number,
  kind: SessionKind = 'remote',
): SessionPresence | undefined {
  const want = normalizeTarget(target);
  if (!want) return undefined;
  return Object.values(map)
    .filter((p) => p.kind === kind && p.target === want && isPresenceLive(p, now))
    .sort((a, b) => b.at - a.at)[0];
}

export function remoteClaimKey(target: string): string | undefined {
  const host = normalizeTarget(target);
  const key = host && TARGET_PATTERN.test(host) ? `direct.host:${host}` : '';
  return key && ID_PATTERN.test(key) ? key : undefined;
}

export function liveSessions(map: PresenceMap, now: number): SessionPresence[] {
  return Object.values(map)
    .filter((p) => isPresenceLive(p, now))
    .sort((a, b) => b.at - a.at);
}

export type SessionLaunch =
  | { kind: 'focus-existing'; presence: SessionPresence }
  | { kind: 'new-window' }
  | { kind: 'in-window' };

export function decideSessionLaunch(opts: {
  onLoopbackOrigin: boolean;
  inSessionWindow: boolean;
  existing: SessionPresence | undefined;
}): SessionLaunch {
  if (opts.existing) return { kind: 'focus-existing', presence: opts.existing };
  if (!opts.onLoopbackOrigin || opts.inSessionWindow) return { kind: 'in-window' };
  return { kind: 'new-window' };
}

type ChannelLike = {
  postMessage: (msg: unknown) => void;
  close: () => void;
  onmessage: ((ev: MessageEvent) => void) | null;
};

export interface SessionBus {
  post: (msg: SessionMessage) => void;
  close: () => void;
}

export function openSessionBus(onMessage: (msg: SessionMessage) => void): SessionBus {
  const Ctor = (globalThis as { BroadcastChannel?: new (name: string) => ChannelLike })
    .BroadcastChannel;
  let channel: ChannelLike | null = null;
  try {
    channel = Ctor ? new Ctor(SESSION_CHANNEL) : null;
  } catch {
    channel = null;
  }
  if (channel) {
    channel.onmessage = (ev) => {
      const msg = parseSessionMessage(ev.data);
      if (msg) onMessage(msg);
    };
  }
  return {
    post: (msg) => {
      try {
        channel?.postMessage(msg);
      } catch {}
    },
    close: () => {
      try {
        channel?.close();
      } catch {}
      channel = null;
    },
  };
}

type StorageLike = Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>;

function safeStorage(): StorageLike | null {
  try {
    return typeof localStorage === 'undefined' ? null : localStorage;
  } catch {
    return null;
  }
}

export function readStoredPresence(now: number, storage = safeStorage()): PresenceMap {
  if (!storage) return {};
  try {
    const raw = JSON.parse(storage.getItem(PRESENCE_STORAGE_KEY) ?? '{}') as unknown;
    if (!raw || typeof raw !== 'object') return {};
    const out: PresenceMap = {};
    for (const value of Object.values(raw as Record<string, unknown>)) {
      const p = parsePresence(value);
      if (p && isPresenceLive(p, now)) out[p.windowId] = p;
    }
    return out;
  } catch {
    return {};
  }
}

export function writeStoredPresence(
  presence: SessionPresence,
  now: number,
  storage = safeStorage(),
): void {
  if (!storage) return;
  try {
    const map = readStoredPresence(now, storage);
    map[presence.windowId] = presence;
    storage.setItem(PRESENCE_STORAGE_KEY, JSON.stringify(map));
  } catch {}
}

export function removeStoredPresence(windowId: string, now: number, storage = safeStorage()): void {
  if (!storage) return;
  try {
    const map = readStoredPresence(now, storage);
    if (!(windowId in map)) return;
    delete map[windowId];
    if (Object.keys(map).length === 0) storage.removeItem(PRESENCE_STORAGE_KEY);
    else storage.setItem(PRESENCE_STORAGE_KEY, JSON.stringify(map));
  } catch {}
}

const localWindowIds = new Set<string>();

export function newWindowId(): string {
  const bytes = new Uint8Array(8);
  globalThis.crypto?.getRandomValues?.(bytes);
  const id = `w${Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')}${Date.now().toString(36)}`;
  localWindowIds.add(id);
  return id;
}

export function withoutLocalSessions(map: PresenceMap): PresenceMap {
  let changed = false;
  const next: PresenceMap = {};
  for (const [id, p] of Object.entries(map)) {
    if (localWindowIds.has(id)) changed = true;
    else next[id] = p;
  }
  return changed ? next : map;
}

type NativeWindowBridge = {
  webkit?: { messageHandlers?: { tailconnectWindow?: { postMessage: (m: unknown) => void } } };
  chrome?: { webview?: { postMessage: (m: unknown) => void } };
};

export function focusThisWindow(win: Window & NativeWindowBridge = window): void {
  // WKWebView and WebView2 ignore window.focus(), so request activation via the native host bridge first.
  try {
    win.webkit?.messageHandlers?.tailconnectWindow?.postMessage({ action: 'focus' });
  } catch {}
  try {
    win.chrome?.webview?.postMessage({ tailconnectWindow: 'focus' });
  } catch {}
  try {
    win.focus();
  } catch {}
}

export function yieldFocus(win: Window & NativeWindowBridge = window): void {
  // SetForegroundWindow rejects calls from background processes, so the active WebView2 window yields foreground rights first.
  try {
    win.chrome?.webview?.postMessage({ tailconnectWindow: 'yield' });
  } catch {}
}

export function requestSessionFocus(
  bus: SessionBus,
  target: string | Pick<SessionPresence, 'roomId' | 'windowId'>,
): void {
  yieldFocus();
  if (typeof target === 'string') bus.post({ type: 'focus-session', roomId: target });
  else bus.post({ type: 'focus-session', roomId: target.roomId, windowId: target.windowId });
}

export function isFocusForWindow(
  msg: Extract<SessionMessage, { type: 'focus-session' }>,
  self: { windowId: string; roomId: string; kind: SessionKind },
): boolean {
  if (msg.windowId) return msg.windowId === self.windowId;
  return self.kind === 'room' && Boolean(self.roomId) && msg.roomId === self.roomId;
}

export function requestDashboardFocus(bus: SessionBus): void {
  yieldFocus();
  bus.post({ type: 'focus-dashboard' });
}

type LockManagerLike = {
  request: (
    name: string,
    options: { ifAvailable: boolean },
    callback: (lock: unknown) => Promise<void> | void,
  ) => Promise<unknown>;
};

export function claimSessionRoom(
  roomId: string,
  locks: LockManagerLike | undefined = (globalThis.navigator as { locks?: LockManagerLike })?.locks,
): { held: Promise<boolean>; release: () => void } {
  if (!locks || !isId(roomId)) return { held: Promise.resolve(true), release: () => {} };
  let release: () => void = () => {};
  const done = new Promise<void>((resolve) => {
    release = resolve;
  });
  const held = new Promise<boolean>((resolve) => {
    locks
      .request(`tailconnect-session:${roomId}`, { ifAvailable: true }, (lock) => {
        if (!lock) {
          resolve(false);
          return;
        }
        resolve(true);
        return done;
      })
      .catch(() => resolve(true));
  });
  return { held, release: () => release() };
}

export const WINDOW_LOCK_PREFIX = 'tailconnect-window:';

export function holdWindowLock(
  windowId: string,
  locks: LockManagerLike | undefined = (globalThis.navigator as { locks?: LockManagerLike })?.locks,
): () => void {
  // Occluded or minimized windows can throttle heartbeat timers past PRESENCE_TTL_MS, while navigator.locks stays held until close.
  if (!locks || !isId(windowId)) return () => {};
  let release: () => void = () => {};
  const done = new Promise<void>((resolve) => {
    release = resolve;
  });
  locks
    .request(`${WINDOW_LOCK_PREFIX}${windowId}`, { ifAvailable: false }, () => done)
    .catch(() => {});
  return () => release();
}

type LockQueryLike = {
  query?: () => Promise<{ held?: Array<{ name?: string }> }>;
};

export async function queryHeldWindowIds(
  locks: LockQueryLike | undefined = (globalThis.navigator as { locks?: LockQueryLike })?.locks,
): Promise<Set<string> | null> {
  if (!locks?.query) return null;
  try {
    const snapshot = await locks.query();
    const ids = new Set<string>();
    for (const lock of snapshot.held ?? []) {
      const name = lock.name ?? '';
      if (name.startsWith(WINDOW_LOCK_PREFIX)) ids.add(name.slice(WINDOW_LOCK_PREFIX.length));
    }
    return ids;
  } catch {
    return null;
  }
}

export function withHeldPresence(
  map: PresenceMap,
  held: Set<string> | null,
  now: number,
): PresenceMap {
  if (!held) return map;
  let changed = false;
  const next: PresenceMap = {};
  for (const [id, p] of Object.entries(map)) {
    if (held.has(id) && !isPresenceLive(p, now)) {
      next[id] = { ...p, at: now };
      changed = true;
    } else next[id] = p;
  }
  return changed ? next : map;
}

export interface SessionWindowContext {
  dedicated: boolean;
  role: SessionWindowRole;
  kind?: SessionKind;
  label: string;
  target?: string;
  roomId?: string;
}

let context: SessionWindowContext | null = null;

export function setSessionWindowContext(next: SessionWindowContext | null): void {
  context = next;
}

export function getSessionWindowContext(): SessionWindowContext | null {
  return context;
}

export interface WindowSessionState {
  roomId: string;
  remote: boolean;
  micOn: boolean;
  camOn: boolean;
  sharing: boolean;
}

let reported: WindowSessionState | null = null;
const reportListeners = new Set<() => void>();

export function reportWindowSession(next: WindowSessionState | null): void {
  const same =
    reported === next ||
    (reported &&
      next &&
      reported.roomId === next.roomId &&
      reported.remote === next.remote &&
      reported.micOn === next.micOn &&
      reported.camOn === next.camOn &&
      reported.sharing === next.sharing);
  if (same) return;
  reported = next;
  for (const fn of reportListeners) fn();
}

export function getReportedWindowSession(): WindowSessionState | null {
  return reported;
}

export function onWindowSessionReport(fn: () => void): () => void {
  reportListeners.add(fn);
  return () => {
    reportListeners.delete(fn);
  };
}

export function buildWindowPresence(
  windowId: string,
  ctx: SessionWindowContext,
  state: WindowSessionState | null,
  now: number,
): SessionPresence {
  const target = ctx.target ? normalizeTarget(ctx.target) : '';
  const roomId = state?.roomId || ctx.roomId || '';
  return {
    windowId,
    roomId,
    role: ctx.role,
    kind: ctx.kind ?? (ctx.role === 'host' ? 'room' : 'join'),
    ...(state && roomId ? {} : { connecting: true }),
    label: ctx.label,
    ...(target ? { target } : {}),
    ...(state?.remote || ctx.kind === 'remote' ? { remote: true } : {}),
    micOn: state?.micOn === true,
    camOn: state?.camOn === true,
    sharing: state?.sharing === true,
    at: now,
  };
}
