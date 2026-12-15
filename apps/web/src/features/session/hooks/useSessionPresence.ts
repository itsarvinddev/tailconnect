import { useCallback, useEffect, useRef } from 'react';
import {
  buildWindowPresence,
  focusThisWindow,
  getReportedWindowSession,
  getSessionWindowContext,
  HEARTBEAT_MS,
  holdWindowLock,
  isFocusForWindow,
  newWindowId,
  onWindowSessionReport,
  openSessionBus,
  removeStoredPresence,
  reportWindowSession,
  requestDashboardFocus,
  type SessionBus,
  writeStoredPresence,
} from '../../../lib/sessionWindow';

export interface SessionPresenceInput {
  roomId: string;
  remote: boolean;
  micOn: boolean;
  camOn: boolean;
  sharing: boolean;
}

export interface SessionPresenceControls {
  /** True when this window was opened by the desktop shell for this session. */
  inSessionWindow: boolean;
  /** Brings the dashboard window forward; the call keeps running here. */
  showDashboard: () => void;
}

/**
 * Reports this session (mic, camera and share state) to the window's presence
 * beacon, which announces it to the dashboard. Call it once in the session
 * view, host or viewer. An empty roomId reports nothing.
 */
export function useSessionPresence({
  roomId,
  remote,
  micOn,
  camOn,
  sharing,
}: SessionPresenceInput): SessionPresenceControls {
  const dedicated = getSessionWindowContext()?.dedicated === true;

  useEffect(() => {
    if (!dedicated || !roomId) return;
    reportWindowSession({ roomId, remote, micOn, camOn, sharing });
  }, [dedicated, roomId, remote, micOn, camOn, sharing]);

  // Back to "connecting" only when the session view goes away.
  useEffect(() => {
    if (!dedicated) return;
    return () => reportWindowSession(null);
  }, [dedicated]);

  const showDashboard = useCallback(() => {
    const bus = openSessionBus(() => {});
    requestDashboardFocus(bus);
    bus.close();
  }, []);

  return { inSessionWindow: dedicated, showDashboard };
}

export interface WindowPresenceOptions {
  /** True while this dedicated window holds its session (connecting or live). */
  active: boolean;
  /** A host window asked to share for someone just given control. */
  onShareForControl?: (roomId: string, participantId: string) => void;
}

/**
 * The presence beacon of a dedicated session window. It announces the window
 * from the moment it holds its claim, while it connects or waits to be let in
 * and then with what the session view reports; holds a Web Lock so a
 * throttled heartbeat does not read as a closed window; and comes to the
 * front when the dashboard asks. Ends the presence when `active` turns false
 * or the window closes.
 */
export function useWindowPresence({ active, onShareForControl }: WindowPresenceOptions): void {
  const windowIdRef = useRef<string>('');
  if (!windowIdRef.current) windowIdRef.current = newWindowId();
  const shareRef = useRef(onShareForControl);
  shareRef.current = onShareForControl;

  useEffect(() => {
    if (!active) return;
    const windowId = windowIdRef.current;
    let lastRoomId = '';
    const snapshot = () => {
      const ctx = getSessionWindowContext();
      if (!ctx?.dedicated) return null;
      return buildWindowPresence(windowId, ctx, getReportedWindowSession(), Date.now());
    };
    const busRef: { current: SessionBus | null } = { current: null };
    const publish = () => {
      const presence = snapshot();
      if (!presence) return;
      lastRoomId = presence.roomId;
      busRef.current?.post({ type: 'presence', presence });
      writeStoredPresence(presence, presence.at);
    };
    busRef.current = openSessionBus((msg) => {
      const self = snapshot();
      if (!self) return;
      if (msg.type === 'focus-session' && isFocusForWindow(msg, self)) {
        focusThisWindow();
      } else if (
        msg.type === 'share-for-control' &&
        self.kind === 'room' &&
        self.roomId &&
        msg.roomId === self.roomId
      ) {
        shareRef.current?.(msg.roomId, msg.participantId);
      }
    });
    const releaseLock = holdWindowLock(windowId);
    publish();
    const timer = window.setInterval(publish, HEARTBEAT_MS);
    const offReport = onWindowSessionReport(publish);
    // A throttled window beats late; beat again the moment it is shown.
    const onVisible = () => {
      if (document.visibilityState === 'visible') publish();
    };
    document.addEventListener('visibilitychange', onVisible);
    let ended = false;
    const end = () => {
      if (ended) return;
      ended = true;
      busRef.current?.post({ type: 'ended', windowId, roomId: lastRoomId });
      removeStoredPresence(windowId, Date.now());
      releaseLock();
    };
    // pagehide covers a closed window; the cleanup covers leaving the session.
    window.addEventListener('pagehide', end);
    return () => {
      window.clearInterval(timer);
      offReport();
      document.removeEventListener('visibilitychange', onVisible);
      window.removeEventListener('pagehide', end);
      end();
      busRef.current?.close();
      busRef.current = null;
    };
  }, [active]);
}
