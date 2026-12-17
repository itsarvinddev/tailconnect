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
  sessions: SessionPresence[];
  map: PresenceMap;
  focusSession: (session: Pick<SessionPresence, 'roomId' | 'windowId'>) => void;
  requestShareForControl: (roomId: string, participantId: string) => void;
}

export function useActiveSessions(enabled: boolean): ActiveSessions {
  const [map, setMap] = useState<PresenceMap>(() =>
    enabled ? readStoredPresence(Date.now()) : {},
  );
  const [heldWindowIds, setHeldWindowIds] = useState<Set<string> | null>(null);
  const heldWindowIdsRef = useRef<Set<string> | null>(null);
  const busRef = useRef<SessionBus | null>(null);

  useEffect(() => {
    if (!enabled) {
      setMap({});
      setHeldWindowIds(null);
      heldWindowIdsRef.current = null;
      return;
    }
    let cancelled = false;
    const reconcile = (prev: PresenceMap): PresenceMap => {
      const now = Date.now();
      const ids = heldWindowIdsRef.current;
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
        return applySessionMessage(withHeldPresence(prev, heldWindowIdsRef.current, now), msg, now);
      });
    });
    busRef.current = bus;
    const onStorage = (ev: StorageEvent) => {
      if (ev.key === null || ev.key === PRESENCE_STORAGE_KEY) setMap(reconcile);
    };
    window.addEventListener('storage', onStorage);
    const refresh = async () => {
      const ids = await queryHeldWindowIds();
      if (cancelled) return;
      heldWindowIdsRef.current = ids;
      setHeldWindowIds(ids);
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
  const others = withHeldPresence(withoutLocalSessions(map), heldWindowIds, now);
  return {
    sessions: liveSessions(others, now),
    map: others,
    focusSession,
    requestShareForControl,
  };
}
