import { useCallback, useEffect, useRef, useState } from 'react';
import {
  applySessionMessage,
  focusThisWindow,
  HEARTBEAT_MS,
  isPresenceLive,
  liveSessions,
  openSessionBus,
  PRESENCE_STORAGE_KEY,
  type PresenceMap,
  queryHeldWindowIds,
  readStoredPresence,
  requestSessionFocus,
  type SessionBus,
  type SessionPresence,
  withHeldPresence,
  withoutLocalSessions,
} from '../../lib/sessionWindow';

export interface ActiveSessions {
  /** Live session windows, newest first. */
  sessions: SessionPresence[];
  /** The full live map, for launch decisions (dedupe). */
  map: PresenceMap;
  /** Asks a session window to come forward. */
  focusSession: (session: Pick<SessionPresence, 'roomId' | 'windowId'>) => void;
  /**
   * Tells the open host window of a room that someone was just given control,
   * so it can start sharing. The window checks the room before it does.
   */
  requestShareForControl: (roomId: string, participantId: string) => void;
}

/**
 * Follows the session windows this dashboard started (or any on this origin)
 * and comes to the front when one asks for the dashboard. `enabled` is false
 * inside a session window itself.
 */
export function useActiveSessions(enabled: boolean): ActiveSessions {
  const [map, setMap] = useState<PresenceMap>(() =>
    enabled ? readStoredPresence(Date.now()) : {},
  );
  // Windows whose Web Lock is held: live even when a throttled (minimized)
  // window's heartbeat runs late. Null when locks cannot be queried.
  const [held, setHeld] = useState<Set<string> | null>(null);
  const heldRef = useRef<Set<string> | null>(null);
  const busRef = useRef<SessionBus | null>(null);

  useEffect(() => {
    if (!enabled) {
      setMap({});
      setHeld(null);
      heldRef.current = null;
      return;
    }
    let cancelled = false;
    // Merges the storage mirror in and keeps only live or lock-held windows.
    const reconcile = (prev: PresenceMap): PresenceMap => {
      const now = Date.now();
      const ids = heldRef.current;
      const merged: PresenceMap = { ...prev };
      for (const [id, p] of Object.entries(readStoredPresence(now))) {
        if (!merged[id] || merged[id].at < p.at) merged[id] = p;
      }
      const next: PresenceMap = {};
      for (const [id, p] of Object.entries(merged)) {
        if (isPresenceLive(p, now) || ids?.has(id)) next[id] = p;
      }
      return next;
    };
    const bus = openSessionBus((msg) => {
      if (msg.type === 'focus-dashboard') {
        focusThisWindow();
        return;
      }
      setMap((prev) => {
        const now = Date.now();
        // applySessionMessage drops stale entries; a lock-held window is not stale.
        return applySessionMessage(withHeldPresence(prev, heldRef.current, now), msg, now);
      });
    });
    busRef.current = bus;
    const onStorage = (ev: StorageEvent) => {
      if (ev.key === null || ev.key === PRESENCE_STORAGE_KEY) setMap(reconcile);
    };
    window.addEventListener('storage', onStorage);
    // Drop windows that stopped beating (crashed or closed without pagehide),
    // unless their lock says they are still open.
    const refresh = async () => {
      const ids = await queryHeldWindowIds();
      if (cancelled) return;
      heldRef.current = ids;
      setHeld(ids);
      setMap(reconcile);
    };
    void refresh();
    const timer = window.setInterval(() => void refresh(), HEARTBEAT_MS);
    return () => {
      cancelled = true;
      window.clearInterval(timer);
      window.removeEventListener('storage', onStorage);
      bus.close();
      busRef.current = null;
    };
  }, [enabled]);

  const focusSession = useCallback((session: Pick<SessionPresence, 'roomId' | 'windowId'>) => {
    if (busRef.current) requestSessionFocus(busRef.current, session);
  }, []);

  const requestShareForControl = useCallback((roomId: string, participantId: string) => {
    busRef.current?.post({ type: 'share-for-control', roomId, participantId });
  }, []);

  const now = Date.now();
  const others = withHeldPresence(withoutLocalSessions(map), held, now);
  return {
    sessions: liveSessions(others, now),
    map: others,
    focusSession,
    requestShareForControl,
  };
}
