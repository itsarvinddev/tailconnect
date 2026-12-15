/**
 * Session window lifecycle.
 *
 * A call or Remote Access session started from the local dashboard runs in its
 * own desktop window, so the dashboard stays usable. The windows talk over a
 * same-origin BroadcastChannel (with a localStorage mirror for windows that
 * open later): the session window announces itself with a heartbeat, the
 * dashboard shows it as the active call, and either side can ask the other to
 * come to the front.
 *
 * Nothing secret crosses this channel: a room id (which the local dashboard
 * already lists), a display label and three on/off flags. Room tokens, PINs
 * and viewer tickets never do.
 */

export const SESSION_CHANNEL = 'tailassist.session-window.v1';
export const PRESENCE_STORAGE_KEY = 'tailassist.session-presence.v1';
export const HEARTBEAT_MS = 2000;
/** A presence record older than this is treated as a closed window. */
export const PRESENCE_TTL_MS = 6500;

const ID_PATTERN = /^[A-Za-z0-9_.:-]{1,128}$/;
const MAX_LABEL = 128;
const TARGET_PATTERN = /^[A-Za-z0-9.:-]{1,253}$/;

export function normalizeTarget(target: string): string {
  return target.trim().replace(/\.$/, '').toLowerCase();
}

export type SessionWindowRole = 'host' | 'viewer';

/**
 * What a session window runs: one of this machine's own meeting rooms (host),
 * Remote Access to a tailnet peer, or a meeting joined as a guest. Lookups
 * match the kind, so Remote Access and a meeting join to the same machine, or
 * a host and its own guest join of one room, never stand in for each other.
 */
export type SessionKind = 'room' | 'remote' | 'join';

export interface SessionPresence {
  /** Identifies one session window instance. */
  windowId: string;
  /** Room id; '' while the window is still connecting and has no room yet. */
  roomId: string;
  role: SessionWindowRole;
  kind: SessionKind;
  /** True while the window connects or waits to be let in. */
  connecting?: boolean;
  label: string;
  /** Remote Access only: the tailnet peer (DNS name or IP) the window controls. */
  target?: string;
  remote?: boolean;
  micOn: boolean;
  camOn: boolean;
  sharing: boolean;
  /** Milliseconds since the epoch of the last heartbeat. */
  at: number;
}

export type SessionMessage =
  | { type: 'presence'; presence: SessionPresence }
  | { type: 'ended'; windowId: string; roomId: string }
  /** Ask a session window (by window id, else by host room) to come to the front. */
  | { type: 'focus-session'; roomId: string; windowId?: string }
  /** Ask the dashboard window to come to the front. */
  | { type: 'focus-dashboard' }
  /**
   * The dashboard approved someone with control for a room whose host window
   * is already open. The host window checks the room on the server before it
   * shares anything; the message alone never starts a share.
   */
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

/** Validates a presence record from another window or from storage. */
export function parsePresence(raw: unknown): SessionPresence | null {
  if (!raw || typeof raw !== 'object') return null;
  const r = raw as Record<string, unknown>;
  if (!isId(r.windowId)) return null;
  if (r.role !== 'host' && r.role !== 'viewer') return null;
  if (typeof r.at !== 'number' || !Number.isFinite(r.at)) return null;
  const connecting = r.connecting === true;
  // Only a connecting window may not know its room yet.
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

/** Validates a channel message; anything malformed is dropped. */
export function parseSessionMessage(raw: unknown): SessionMessage | null {
  if (!raw || typeof raw !== 'object') return null;
  const r = raw as Record<string, unknown>;
  switch (r.type) {
    case 'presence': {
      const presence = parsePresence(r.presence);
      return presence ? { type: 'presence', presence } : null;
    }
    case 'ended':
      // A window that closes while still connecting has no room yet.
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

/** Live session windows keyed by window id, newest heartbeat kept. */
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

/** The live session window of one kind for a room, if one exists. */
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

/** The live window of one kind (Remote Access by default) for a tailnet peer. */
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

/**
 * The Web Lock key a Remote Access window holds for its peer, in the shape
 * claimSessionRoom accepts. Meeting joins use their own `join.` keys, so
 * Remote Access and a meeting on one machine never block each other.
 */
export function remoteClaimKey(target: string): string | undefined {
  const host = normalizeTarget(target);
  const key = host && TARGET_PATTERN.test(host) ? `direct.host:${host}` : '';
  return key && ID_PATTERN.test(key) ? key : undefined;
}

/** Live sessions, newest first. */
export function liveSessions(map: PresenceMap, now: number): SessionPresence[] {
  return Object.values(map)
    .filter((p) => isPresenceLive(p, now))
    .sort((a, b) => b.at - a.at);
}

export type SessionLaunch =
  /** A window for this room is already open: bring it forward, do not open another. */
  | { kind: 'focus-existing'; presence: SessionPresence }
  /** Ask the desktop shell for a dedicated window. */
  | { kind: 'new-window' }
  /** Run the session in this window (browser tab, guest, or no desktop shell). */
  | { kind: 'in-window' };

/** Decides how the dashboard starts a session for a room. */
export function decideSessionLaunch(opts: {
  onLoopbackOrigin: boolean;
  inSessionWindow: boolean;
  existing: SessionPresence | undefined;
}): SessionLaunch {
  if (opts.existing) return { kind: 'focus-existing', presence: opts.existing };
  if (!opts.onLoopbackOrigin || opts.inSessionWindow) return { kind: 'in-window' };
  return { kind: 'new-window' };
}

// ---------------------------------------------------------------------------
// Transport

type ChannelLike = {
  postMessage: (msg: unknown) => void;
  close: () => void;
  onmessage: ((ev: MessageEvent) => void) | null;
};

export interface SessionBus {
  post: (msg: SessionMessage) => void;
  close: () => void;
}

/**
 * Opens the session channel. Falls back to a no-op bus when BroadcastChannel
 * is missing (old embedded WebKit); presence then still flows via storage.
 */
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
      } catch {
        // Channel closed while the window unloads.
      }
    },
    close: () => {
      try {
        channel?.close();
      } catch {
        // Already closed.
      }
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

/** Reads the presence mirror, dropping anything malformed or stale. */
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
  } catch {
    // Storage full or blocked: the channel still carries presence.
  }
}

export function removeStoredPresence(windowId: string, now: number, storage = safeStorage()): void {
  if (!storage) return;
  try {
    const map = readStoredPresence(now, storage);
    if (!(windowId in map)) return;
    delete map[windowId];
    if (Object.keys(map).length === 0) storage.removeItem(PRESENCE_STORAGE_KEY);
    else storage.setItem(PRESENCE_STORAGE_KEY, JSON.stringify(map));
  } catch {
    // Ignore.
  }
}

// Presence ids announced from this window. The dashboard ignores them: a
// session running in this same window is not "open in another window".
const localWindowIds = new Set<string>();

export function newWindowId(): string {
  const bytes = new Uint8Array(8);
  globalThis.crypto?.getRandomValues?.(bytes);
  const id = `w${Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')}${Date.now().toString(36)}`;
  localWindowIds.add(id);
  return id;
}

/** Drops this window's own sessions from a presence map. */
export function withoutLocalSessions(map: PresenceMap): PresenceMap {
  let changed = false;
  const next: PresenceMap = {};
  for (const [id, p] of Object.entries(map)) {
    if (localWindowIds.has(id)) changed = true;
    else next[id] = p;
  }
  return changed ? next : map;
}

// ---------------------------------------------------------------------------
// Bringing a window to the front

type NativeWindowBridge = {
  webkit?: { messageHandlers?: { tailassistWindow?: { postMessage: (m: unknown) => void } } };
  chrome?: { webview?: { postMessage: (m: unknown) => void } };
};

/**
 * Brings this window to the front. Desktop shells get a native request (a
 * page's own window.focus() is ignored by WKWebView and WebView2); browsers
 * get window.focus(), which they may refuse without a user gesture.
 */
export function focusThisWindow(win: Window & NativeWindowBridge = window): void {
  try {
    win.webkit?.messageHandlers?.tailassistWindow?.postMessage({ action: 'focus' });
  } catch {
    // Older Mac app without the bridge.
  }
  try {
    win.chrome?.webview?.postMessage({ tailassistWindow: 'focus' });
  } catch {
    // Not a WebView2 window.
  }
  try {
    win.focus();
  } catch {
    // Ignored.
  }
}

/**
 * Lets another TailConnect window take the foreground next. Windows refuses
 * SetForegroundWindow to a process that is not in front, so the window the
 * user just clicked in hands it over before asking the other one to come up.
 */
export function yieldFocus(win: Window & NativeWindowBridge = window): void {
  try {
    win.chrome?.webview?.postMessage({ tailassistWindow: 'yield' });
  } catch {
    // Not a WebView2 window.
  }
}

/** Asks a session window to come forward: by window id when known, else by host room. */
export function requestSessionFocus(
  bus: SessionBus,
  target: string | Pick<SessionPresence, 'roomId' | 'windowId'>,
): void {
  yieldFocus();
  if (typeof target === 'string') bus.post({ type: 'focus-session', roomId: target });
  else bus.post({ type: 'focus-session', roomId: target.roomId, windowId: target.windowId });
}

/** True when a focus request is meant for this window. */
export function isFocusForWindow(
  msg: Extract<SessionMessage, { type: 'focus-session' }>,
  self: { windowId: string; roomId: string; kind: SessionKind },
): boolean {
  if (msg.windowId) return msg.windowId === self.windowId;
  // A request by room alone comes from the dashboard's host room list.
  return self.kind === 'room' && Boolean(self.roomId) && msg.roomId === self.roomId;
}

/** Asks the dashboard window to come forward. */
export function requestDashboardFocus(bus: SessionBus): void {
  yieldFocus();
  bus.post({ type: 'focus-dashboard' });
}

// ---------------------------------------------------------------------------
// One window per room

type LockManagerLike = {
  request: (
    name: string,
    options: { ifAvailable: boolean },
    callback: (lock: unknown) => Promise<void> | void,
  ) => Promise<unknown>;
};

/**
 * Claims the room for this window with a Web Lock, so a second window for the
 * same room can tell it is a duplicate. Resolves true when this window holds
 * the claim (or locks are unsupported), false when another window holds it.
 * The claim is released by `release()` or when the window closes.
 */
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
      .request(`tailassist-session:${roomId}`, { ifAvailable: true }, (lock) => {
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

// ---------------------------------------------------------------------------
// Liveness that survives timer throttling

/**
 * A session window also holds a Web Lock for its whole life. A minimized or
 * occluded window may have its heartbeat timer throttled past the TTL; the
 * lock stays held until the window closes, so the dashboard keeps it live.
 */
export const WINDOW_LOCK_PREFIX = 'tailassist-window:';

export function holdWindowLock(
  windowId: string,
  locks: LockManagerLike | undefined = (globalThis.navigator as { locks?: LockManagerLike })?.locks,
): () => void {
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

/** Window ids whose window lock is held, or null when locks cannot be queried. */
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

/**
 * Keeps windows whose lock is still held live at `now`, whatever their last
 * heartbeat; drops stale windows whose lock is gone. With no lock data the
 * heartbeat alone decides.
 */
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

// ---------------------------------------------------------------------------
// What this window is

export interface SessionWindowContext {
  /** True when this window was opened by the desktop shell for one session. */
  dedicated: boolean;
  role: SessionWindowRole;
  kind?: SessionKind;
  label: string;
  target?: string;
  /** A host window's room, known before the session view mounts. */
  roomId?: string;
}

let context: SessionWindowContext | null = null;

/** Set by the app shell when it knows what this window shows. */
export function setSessionWindowContext(next: SessionWindowContext | null): void {
  context = next;
}

export function getSessionWindowContext(): SessionWindowContext | null {
  return context;
}

// ---------------------------------------------------------------------------
// The session view's state, reported to this window's presence beacon

export interface WindowSessionState {
  roomId: string;
  remote: boolean;
  micOn: boolean;
  camOn: boolean;
  sharing: boolean;
}

let reported: WindowSessionState | null = null;
const reportListeners = new Set<() => void>();

/** The session view reports its state here; null when it unmounts. */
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

/**
 * This window's presence: what the session view reported, or a connecting
 * record (room unknown, nothing live) until it mounts.
 */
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
