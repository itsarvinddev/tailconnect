import type {
  ApprovalState,
  AuditLogEntry,
  HealthResponse,
  Room,
  SignalEnvelope,
  TailnetPeer,
  TailnetStatusResponse,
} from '@tailassist/protocol';
import { UserCheck, UserX } from 'lucide-react';
import { lazy, Suspense, useCallback, useEffect, useRef, useState } from 'react';
import type { Page } from './components/shell/AppShell';
import { Button } from './components/ui/Button';
import { ActiveCallBanner } from './features/home/ActiveCallBanner';
import type { JoinModalResult } from './features/home/JoinSessionModal';
import { useActiveSessions } from './features/home/useActiveSessions';
import { useWindowPresence } from './features/session/hooks/useSessionPresence';
import { ApiError, api } from './lib/api';
import { t as translate, useHostI18n, useI18n } from './lib/i18n';
import {
  cleanJoinPin,
  findOpenJoinSession,
  joinClaimKey,
  joinPresenceTarget,
  parseViewerJoin,
  TAILCAT_CLAIM_KEY,
  toViewerJoinWire,
  type WindowJoin,
} from './lib/joinWindow';
import { clearRoomParticipantSessions } from './lib/participantSession';
import { parseJoinTarget, setApiBasePath } from './lib/remoteTarget';
import {
  loadSavedTailcatHosts,
  removeSavedTailcatHost,
  type SavedTailcatHost,
  upsertSavedTailcatHost,
} from './lib/savedTailcat';
import {
  claimSessionRoom,
  decideSessionLaunch,
  findLiveRemoteSession,
  findLiveSession,
  focusThisWindow,
  getReportedWindowSession,
  openSessionBus,
  readStoredPresence,
  remoteClaimKey,
  requestSessionFocus,
  type SessionPresence,
  setSessionWindowContext,
} from './lib/sessionWindow';
import { isTailnetPeersPollable, reconcilePeerList } from './lib/tailnetPolling';
import {
  chooseRemoteAccessMode,
  findViewerPeer,
  isLoopbackOrigin,
  readViewerTicket,
  stripViewerParam,
  VIEWER_PARAM,
  viewerDocumentTitle,
} from './lib/viewerWindow';
import { SignalingSocket } from './lib/ws';

const GuestJoinView = lazy(() =>
  import('./features/guest/GuestJoinView').then((m) => ({ default: m.GuestJoinView })),
);
const HomeView = lazy(() =>
  import('./features/home/HomeView').then((m) => ({ default: m.HomeView })),
);
const JoinSessionModal = lazy(() =>
  import('./features/home/JoinSessionModal').then((m) => ({ default: m.JoinSessionModal })),
);
const SessionWorkspace = lazy(() =>
  import('./features/session/SessionWorkspace').then((m) => ({ default: m.SessionWorkspace })),
);
const SettingsPanel = lazy(() =>
  import('./features/settings/SettingsPanel').then((m) => ({ default: m.SettingsPanel })),
);

function ViewLoadingFallback() {
  // `common.loading` is a guest string; this fallback also shows on guest pages.
  const { t } = useI18n();
  return (
    <div className="flex flex-1 items-center justify-center bg-canvas p-8 text-sm text-ink-3">
      {t('common.loading')}
    </div>
  );
}

type ViewKey = Page | 'session';

// The localStorage key savedTailcat.ts keeps Tailcat bookmarks under.
const SAVED_TAILCAT_STORAGE_KEY = 'tailassist.saved_tailcat_hosts';

// Read once at start-up and removed from the address bar straight away, so the
// one-time ticket never lingers in history or survives a reload.
function takeStartupViewerTicket(): string | null {
  if (typeof window === 'undefined') return null;
  if (!new URLSearchParams(window.location.search).has(VIEWER_PARAM)) return null;
  const ticket = readViewerTicket(window.location.search);
  window.history.replaceState(window.history.state, '', stripViewerParam(window.location.href));
  return ticket && isLoopbackOrigin(window.location) ? ticket : null;
}

const startupViewerTicket = takeStartupViewerTicket();

// Asks the window that already holds a session to come forward: a presence
// by its window id, a bare room id as that room's host window.
function focusOtherSessionWindow(target: string | Pick<SessionPresence, 'roomId' | 'windowId'>) {
  const bus = openSessionBus(() => {});
  requestSessionFocus(bus, target);
  bus.close();
}

// After the shell opens a session window, a repeat click is ignored for this
// long: the new window needs a moment to boot and announce itself.
const LAUNCH_BRIDGE_MS = 5000;

// A dedicated session window shows either Remote Access to a peer or one of
// this machine's own meeting rooms (roomId). `duplicate` means another window
// already holds the same session.
type ViewerWindowState =
  | { phase: 'connecting'; label: string; roomId?: string }
  | { phase: 'error'; label: string; message: string; roomId?: string }
  | { phase: 'duplicate'; label: string; roomId?: string }
  | { phase: 'session'; label: string; roomId?: string }
  | { phase: 'closing'; label: string; roomId?: string };

function localNameFromStatus(
  status: Partial<Pick<TailnetStatusResponse, 'self_display_name' | 'self_login' | 'hostname'>>,
  healthHostname?: string,
): string {
  const display = status.self_display_name?.trim();
  if (display) return display;
  const login = status.self_login?.trim();
  if (login) {
    const localPart = login.split('@')[0]?.trim();
    if (localPart) return localPart;
    return login;
  }
  const host = status.hostname?.trim() || healthHostname?.trim() || '';
  if (host && host.toLowerCase() !== 'tailassist') return host;
  return translate('home.peer');
}

interface ActiveGuestLink {
  roomId: string;
  token: string;
  initialPin?: string;
  initialParticipantId?: string;
  initialApprovalState?: ApprovalState;
  initialDisplayName?: string;
  knownIdentity?: boolean;
  directRemote?: boolean;
  proxyPrefix?: string;
  remoteHostLabel?: string;
  remoteHostOS?: string;
}

export function App() {
  const [guestLink, setGuestLink] = useState<ActiveGuestLink | null>(() => {
    const params = new URLSearchParams(window.location.search);
    const roomId = params.get('room')?.trim();
    const token = params.get('token')?.trim();
    const initialPin = params.get('pin')?.trim() || undefined;
    return roomId && token ? { roomId, token, initialPin } : null;
  });
  // A guest who opened an invite link sees no host screens, so the host-only
  // translation tables stay off their page.
  const { t } = useHostI18n(guestLink === null);

  const [joinModalOpen, setJoinModalOpen] = useState(false);
  const [viewerWindow, setViewerWindow] = useState<ViewerWindowState | null>(() =>
    startupViewerTicket ? { phase: 'connecting', label: '' } : null,
  );
  const viewerStartedRef = useRef(false);
  // Web Locks this window holds for its session (room, join, Remote Access
  // peer, Tailcat tunnel), released when the join fails or the window leaves.
  const claimsRef = useRef(new Map<string, () => void>());
  // True once a dedicated window holds its session claim: only then does it
  // announce itself and, for a meeting room, hold the host socket.
  const [windowClaimed, setWindowClaimed] = useState(false);
  // Session windows the dashboard just asked the shell for, by session key.
  const launchingRef = useRef(new Map<string, number>());

  const [view, setView] = useState<ViewKey>('home');
  const [activeRoomId, setActiveRoomId] = useState<string | null>(null);
  const [autoStartShare, setAutoStartShare] = useState(false);
  // A meeting window opened by quick-approve "allow control" shares this screen once.
  const [windowAutoShare, setWindowAutoShare] = useState(false);

  const [health, setHealth] = useState<HealthResponse | null>(null);
  const [tailnetStatus, setTailnetStatus] = useState<TailnetStatusResponse | null>(null);
  const [peers, setPeers] = useState<TailnetPeer[]>([]);
  const [savedTailcatHosts, setSavedTailcatHosts] = useState<SavedTailcatHost[]>(() =>
    loadSavedTailcatHosts(),
  );
  // A Tailcat join running in its own window may bookmark the host; follow it here.
  useEffect(() => {
    const onStorage = (ev: StorageEvent) => {
      if (ev.key === null || ev.key === SAVED_TAILCAT_STORAGE_KEY) {
        setSavedTailcatHosts(loadSavedTailcatHosts());
      }
    };
    window.addEventListener('storage', onStorage);
    return () => window.removeEventListener('storage', onStorage);
  }, []);
  const [rooms, setRooms] = useState<Room[]>([]);
  const [roomsLoaded, setRoomsLoaded] = useState(false);
  const [auditLogs, setAuditLogs] = useState<AuditLogEntry[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [hostSignal, setHostSignal] = useState<{ seq: number; env: SignalEnvelope } | null>(null);
  const hostSignalSeqRef = useRef(0);
  const tailnetStatusRef = useRef<TailnetStatusResponse | null>(null);

  const loadState = useCallback(async () => {
    try {
      if (guestLink) {
        const h = await api.getHealth();
        setHealth(h);
        setError(null);
        return;
      }
      const shouldFetchPeersNow =
        tailnetStatusRef.current === null || isTailnetPeersPollable(tailnetStatusRef.current);
      const [h, r, ts, p, audit] = await Promise.all([
        api.getHealth(),
        api.listRooms(),
        api.getTailnetStatus(),
        shouldFetchPeersNow ? api.getTailnetPeers() : Promise.resolve(null),
        api.getAuditLogs(20),
      ]);
      tailnetStatusRef.current = ts;
      const pollableNow = isTailnetPeersPollable(ts);
      const resolvedPeers = pollableNow && p === null ? await api.getTailnetPeers() : p;
      setHealth(h);
      setRooms(r.rooms ?? []);
      setRoomsLoaded(true);
      setTailnetStatus(ts);
      setPeers((prev) => reconcilePeerList(prev, pollableNow ? (resolvedPeers?.peers ?? []) : []));
      setAuditLogs(audit.logs ?? []);
      setError(null);
    } catch (err) {
      setError([t('home.agentOffline'), err instanceof Error ? err.message : ''].join(' ').trim());
    }
  }, [guestLink, t]);

  useEffect(() => {
    void loadState();
    // Guest viewers use live WebSocket + WebRTC and do not need background HTTP polling.
    if (guestLink) return;
    const timer = window.setInterval(() => {
      void loadState();
    }, 2500);
    const onFocusOrVisible = () => {
      if (document.visibilityState === 'visible') {
        void loadState();
      }
    };
    window.addEventListener('focus', onFocusOrVisible);
    document.addEventListener('visibilitychange', onFocusOrVisible);
    return () => {
      window.clearInterval(timer);
      window.removeEventListener('focus', onFocusOrVisible);
      document.removeEventListener('visibilitychange', onFocusOrVisible);
    };
  }, [loadState, guestLink]);

  // The room a dedicated meeting window hosts; empty everywhere else.
  const windowRoomId = viewerWindow?.roomId ?? '';
  const activeRoom = windowRoomId
    ? rooms.find((r) => r.id === windowRoomId && !r.closed)
    : (rooms.find((r) => r.id === activeRoomId && !r.closed) ?? rooms.find((r) => !r.closed));

  // Session windows started from this dashboard, for the active call banner
  // and so a second click focuses the open window instead of opening another.
  const activeSessions = useActiveSessions(viewerWindow === null && guestLink === null);

  // Single non-colliding presence WebSocket for p_host so knock notifications arrive instantly.
  // A meeting window holds it for its room; the dashboard then leaves that room
  // to the window (two p_host sockets would collide) and relies on polling.
  const roomHeldElsewhere =
    !windowRoomId &&
    Boolean(activeRoom && findLiveSession(activeSessions.map, activeRoom.id, Date.now()));
  // A meeting window holds the socket only once it owns the room: a duplicate
  // window, or one still connecting, must not collide with the real one.
  const windowOwnsRoom = !windowRoomId || (windowClaimed && viewerWindow?.phase === 'session');
  const primaryRoomId = roomHeldElsewhere || !windowOwnsRoom ? '' : (activeRoom?.id ?? '');
  const primaryRoomToken = roomHeldElsewhere || !windowOwnsRoom ? '' : (activeRoom?.token ?? '');
  // A Remote Access viewer window never shows the host dashboard, so it must not hold the host presence socket.
  const inViewerWindow = viewerWindow !== null && !windowRoomId;
  useEffect(() => {
    if (guestLink || inViewerWindow || !primaryRoomId || !primaryRoomToken) return;
    const sock = new SignalingSocket({
      roomId: primaryRoomId,
      participantId: 'p_host',
      token: primaryRoomToken,
      onMessage: (env) => {
        if (
          env.type === 'approval_update' ||
          env.type === 'peer_joined' ||
          env.type === 'peer_left' ||
          env.type === 'permission_update'
        ) {
          void loadState();
        }
        if (
          env.type === 'chat_message' ||
          env.type === 'transfer_update' ||
          env.type === 'clipboard_event' ||
          env.type === 'permission_update' ||
          env.type === 'annotation' ||
          env.type === 'peer_joined' ||
          env.type === 'peer_left'
        ) {
          hostSignalSeqRef.current += 1;
          setHostSignal({ seq: hostSignalSeqRef.current, env });
        }
      },
    });
    sock.connect();
    return () => sock.close();
  }, [guestLink, inViewerWindow, primaryRoomId, primaryRoomToken, loadState]);

  const pendingTotal = rooms.reduce((sum, room) => sum + (room.closed ? 0 : room.pending_count), 0);
  const isOffline = Boolean(error) || health?.status !== 'ok';

  useEffect(() => {
    setApiBasePath(guestLink?.proxyPrefix ?? '');
    return () => {
      if (guestLink?.proxyPrefix) {
        setApiBasePath('');
      }
    };
  }, [guestLink?.proxyPrefix]);

  const hasKnownLocalIdentity = Boolean(
    tailnetStatus?.self_display_name?.trim() || tailnetStatus?.self_login?.trim(),
  );

  const selfDisplayName = tailnetStatus?.self_display_name;
  const selfLogin = tailnetStatus?.self_login;
  const selfHostname = tailnetStatus?.hostname;
  const localDisplayName = useCallback(
    () =>
      localNameFromStatus(
        { self_display_name: selfDisplayName, self_login: selfLogin, hostname: selfHostname },
        health?.hostname,
      ),
    [selfDisplayName, selfLogin, selfHostname, health?.hostname],
  );

  // Takes a session Web Lock once per window; true when this window holds it.
  const claimOnce = useCallback(async (key: string): Promise<boolean> => {
    if (claimsRef.current.has(key)) return true;
    const claim = claimSessionRoom(key);
    if (!(await claim.held)) {
      claim.release();
      return false;
    }
    claimsRef.current.set(key, claim.release);
    return true;
  }, []);

  const releaseClaim = useCallback((key: string) => {
    claimsRef.current.get(key)?.();
    claimsRef.current.delete(key);
  }, []);

  const releaseClaims = useCallback(() => {
    for (const release of claimsRef.current.values()) release();
    claimsRef.current.clear();
    setWindowClaimed(false);
  }, []);

  // False when a window for this session was just requested (a double click).
  const beginLaunch = useCallback((key: string): boolean => {
    const now = Date.now();
    const until = launchingRef.current.get(key);
    if (until !== undefined && until > now) return false;
    launchingRef.current.set(key, now + 60_000);
    return true;
  }, []);

  const endLaunch = useCallback((key: string, opened: boolean) => {
    if (opened) launchingRef.current.set(key, Date.now() + LAUNCH_BRIDGE_MS);
    else launchingRef.current.delete(key);
  }, []);

  // On the local dashboard a meeting join runs in its own window, which joins
  // by itself: the dashboard stays usable and only one participant is created.
  // The PIN or invite token reaches that window only through the one-time
  // ticket. False means run the join in this window instead (browser tab, no
  // desktop shell, or already inside a session window).
  const launchJoinWindow = useCallback(
    async (join: WindowJoin, label: string): Promise<boolean> => {
      if (viewerWindow !== null || guestLink !== null || !isLoopbackOrigin(window.location)) {
        return false;
      }
      // One window per meeting, host or Tailcat tunnel: bring the open one forward.
      const open = findOpenJoinSession(activeSessions.map, join, Date.now());
      if (open) {
        activeSessions.focusSession(open);
        // The agent holds one Tailcat tunnel: say why no new one was opened.
        if (join.kind === 'tailcat') throw new Error(t('sessionWindow.tailcatBusy'));
        return true;
      }
      const launchKey = `join:${joinClaimKey(join) ?? toViewerJoinWire(join).target ?? ''}`;
      if (!beginLaunch(launchKey)) return true;
      const reply = await api
        .openViewerWindow({ join: toViewerJoinWire(join), label })
        .catch(() => null);
      const opened = chooseRemoteAccessMode(true, reply) === 'new-window';
      endLaunch(launchKey, opened);
      return opened;
    },
    [activeSessions, beginLaunch, endLaunch, guestLink, t, viewerWindow],
  );

  const joinResolvedInWindow = useCallback(
    (result: JoinModalResult) => {
      setJoinModalOpen(false);
      setApiBasePath(result.proxyPrefix);
      const resolvedName =
        result.displayName?.trim() || (hasKnownLocalIdentity ? localDisplayName() : undefined);
      setGuestLink({
        roomId: result.roomId,
        token: result.token,
        initialPin: result.pin,
        initialParticipantId: result.participantId,
        initialApprovalState: result.approvalState,
        initialDisplayName: resolvedName,
        knownIdentity: hasKnownLocalIdentity || Boolean(result.displayName?.trim()),
        directRemote: result.directRemote,
        proxyPrefix: result.proxyPrefix,
        remoteHostLabel: result.hostLabel,
      });
    },
    [hasKnownLocalIdentity, localDisplayName],
  );

  const handleJoinResolved = useCallback(
    async (result: JoinModalResult) => {
      const opened = await launchJoinWindow(
        {
          kind: 'invite',
          proxyPrefix: result.proxyPrefix,
          roomId: result.roomId,
          token: result.token,
          ...(result.pin ? { pin: result.pin } : {}),
          ...(result.displayName ? { displayName: result.displayName } : {}),
          hostLabel: result.hostLabel,
        },
        result.hostLabel,
      );
      if (opened) {
        setJoinModalOpen(false);
        return;
      }
      joinResolvedInWindow(result);
    },
    [joinResolvedInWindow, launchJoinWindow],
  );

  // Zero-account seamless in-app Tailcat P2P connect:
  // Connects over WireGuard + loopback TURN proxy and automatically picks:
  //  - 1-click unattended remote access (when the remote host enabled unattended self-machine mode), or
  //  - Safe Guest Approval knock / PIN join (default when connecting with strangers).
  const connectTailcatAs = useCallback(
    async (
      address: string,
      opts: { pin?: string; roomId?: string; token?: string; label?: string } | undefined,
      myName: string,
    ) => {
      const cleanAddr = address.trim();
      if (!cleanAddr) {
        throw new Error(t('host.tailcatInvalidAddress'));
      }
      // The agent holds one Tailcat tunnel. Another window that owns it keeps
      // it: connecting here would replace the tunnel under that session.
      if (!(await claimOnce(TAILCAT_CLAIM_KEY))) {
        throw new Error(t('sessionWindow.tailcatBusy'));
      }
      let tunnel: Awaited<ReturnType<typeof api.connectTailcat>>;
      try {
        tunnel = await api.connectTailcat({ address: cleanAddr });
      } catch (err) {
        releaseClaim(TAILCAT_CLAIM_KEY);
        throw err;
      }
      const proxyPrefix = tunnel.proxy_prefix || '/api/tailcat/proxy';
      const cleanPin = (opts?.pin ?? '').replace(/\D/g, '');
      setApiBasePath(proxyPrefix);
      try {
        const remoteHealth = await api.getHealth();
        const remoteLabel =
          opts?.label?.trim() ||
          remoteHealth.machine_name?.trim() ||
          remoteHealth.hostname?.trim() ||
          t('home.tailcat');
        const isUnattended = remoteHealth.mode === 'tailcat_direct';

        if (opts?.roomId && opts?.token) {
          setGuestLink({
            roomId: opts.roomId,
            token: opts.token,
            initialPin: cleanPin.length === 6 ? cleanPin : undefined,
            initialDisplayName: myName,
            knownIdentity: true,
            proxyPrefix,
            remoteHostLabel: remoteLabel,
            remoteHostOS: remoteHealth.host_os,
          });
          return;
        }

        const resp = isUnattended
          ? await api.directRemoteAccess({ display_name: myName, direct_remote: true })
          : cleanPin.length === 6
            ? await api.joinByPIN({ pin: cleanPin, display_name: myName })
            : await api.directConnect({ display_name: myName });

        if (!resp.room_id || !resp.token) {
          throw new Error(t('home.incomplete'));
        }

        // Automatically bookmark unattended self-machines for 1-click reconnect next time.
        if (isUnattended) {
          setSavedTailcatHosts(
            upsertSavedTailcatHost({
              address: cleanAddr,
              label: remoteLabel,
              hostOS: remoteHealth.host_os,
              unattended: true,
            }),
          );
        }

        setGuestLink({
          roomId: resp.room_id,
          token: resp.token,
          initialPin: resp.pin ?? (cleanPin.length === 6 ? cleanPin : undefined),
          initialParticipantId: resp.participant.id,
          initialApprovalState: resp.participant.approval_state,
          initialDisplayName: resp.participant.display_name || myName,
          knownIdentity: true,
          directRemote: Boolean(resp.direct_remote || isUnattended),
          proxyPrefix,
          remoteHostLabel: remoteLabel,
          remoteHostOS: remoteHealth.host_os,
        });
      } catch (err) {
        setApiBasePath('');
        // This window opened the tunnel and holds its claim, so it may close it.
        void api.connectTailcat({ disconnect: true }).catch(() => {});
        releaseClaim(TAILCAT_CLAIM_KEY);
        throw err;
      }
    },
    [claimOnce, releaseClaim, t],
  );

  const handleConnectTailcat = useCallback(
    async (
      address: string,
      opts?: { pin?: string; roomId?: string; token?: string; label?: string },
    ) => {
      const cleanAddr = address.trim();
      if (!cleanAddr) {
        throw new Error(t('host.tailcatInvalidAddress'));
      }
      const hostLabel = opts?.label?.trim();
      const pin = cleanJoinPin(opts?.pin);
      const join: WindowJoin = {
        kind: 'tailcat',
        address: cleanAddr,
        ...(pin ? { pin } : {}),
        ...(opts?.roomId && opts?.token ? { roomId: opts.roomId, token: opts.token } : {}),
        ...(hostLabel ? { hostLabel } : {}),
      };
      if (await launchJoinWindow(join, hostLabel || t('home.tailcat'))) return;
      await connectTailcatAs(cleanAddr, opts, localDisplayName());
    },
    [connectTailcatAs, launchJoinWindow, localDisplayName, t],
  );

  // TeamViewer-style direct in-app connection to any Tailnet machine, Host+PIN, or Tailcat tc... code.
  // Never opens an external browser tab — connects straight inside TailConnect via
  // the local WireGuard proxy (/api/remote/... or /api/tailcat/proxy/...).
  const connectTargetAs = useCallback(
    async (target: string, pin: string | undefined, myName: string) => {
      const cleanTarget = target.trim();
      if (!cleanTarget) {
        throw new Error(t('home.targetHint'));
      }
      const parsed = parseJoinTarget(cleanTarget);
      if (parsed && parsed.kind === 'tailcat') {
        await connectTailcatAs(
          parsed.address,
          { pin: parsed.pin ?? pin, roomId: parsed.roomId, token: parsed.token },
          myName,
        );
        return;
      }
      const probe = await api.probeRemoteHost(cleanTarget);
      if (!probe.reachable || !probe.proxy_prefix) {
        throw new Error(
          [t('home.unreachable', { name: cleanTarget }), probe.error].filter(Boolean).join(' '),
        );
      }

      const cleanPin = (pin ?? '').replace(/\D/g, '');
      const remoteMode =
        probe.health && typeof probe.health.mode === 'string' ? probe.health.mode : '';
      if (remoteMode === 'guest_funnel' && cleanPin.length !== 6) {
        throw new Error(t('home.funnelPin'));
      }
      setApiBasePath(probe.proxy_prefix);
      try {
        const resp =
          cleanPin.length === 6
            ? await api.joinByPIN({ pin: cleanPin, display_name: myName })
            : await api.directConnect({ display_name: myName });
        if (!resp.room_id || !resp.token) {
          throw new Error(t('home.incomplete'));
        }
        setGuestLink({
          roomId: resp.room_id,
          token: resp.token,
          initialPin: resp.pin ?? (cleanPin.length === 6 ? cleanPin : undefined),
          initialParticipantId: resp.participant.id,
          initialApprovalState: resp.participant.approval_state,
          initialDisplayName: resp.participant.display_name || myName,
          knownIdentity: true,
          directRemote: Boolean(resp.direct_remote),
          proxyPrefix: probe.proxy_prefix,
          remoteHostLabel: probe.target || cleanTarget,
          remoteHostOS: probe.health?.host_os,
        });
      } catch (err) {
        setApiBasePath('');
        throw err;
      }
    },
    [connectTailcatAs, t],
  );

  const handleConnectTarget = useCallback(
    async (target: string, pin?: string, label?: string) => {
      const cleanTarget = target.trim();
      if (!cleanTarget) {
        throw new Error(t('home.targetHint'));
      }
      const parsed = parseJoinTarget(cleanTarget);
      if (parsed && parsed.kind === 'tailcat') {
        await handleConnectTailcat(parsed.address, {
          pin: parsed.pin ?? pin,
          roomId: parsed.roomId,
          token: parsed.token,
        });
        return;
      }
      const cleanPin = cleanJoinPin(pin);
      const join: WindowJoin = {
        kind: 'target',
        target: cleanTarget,
        ...(cleanPin ? { pin: cleanPin } : {}),
      };
      if (await launchJoinWindow(join, label?.trim() || cleanTarget)) return;
      await connectTargetAs(cleanTarget, pin, localDisplayName());
    },
    [connectTargetAs, handleConnectTailcat, launchJoinWindow, localDisplayName, t],
  );

  // One-click Direct Remote Access to any of your OWN Tailscale devices:
  // skips meeting lobby, skips PIN, skips approval prompt, starts screen share
  // & remote control immediately, and shows the floating hideable HUD on the controlled screen.
  const runDirectRemoteAccess = useCallback(
    async (peer: TailnetPeer, myName: string) => {
      const target = peer.dns_name || peer.tailnet_ips?.[0];
      if (!target) {
        throw new Error(t('home.noAddress', { name: peer.hostname }));
      }
      const probe = await api.probeRemoteHost(target);
      if (!probe.reachable || !probe.proxy_prefix) {
        throw new Error(
          [t('home.unreachable', { name: peer.hostname }), probe.error].filter(Boolean).join(' '),
        );
      }
      setApiBasePath(probe.proxy_prefix);
      try {
        const resp = await api.directRemoteAccess({
          display_name: myName,
          direct_remote: true,
        });
        if (!resp.room_id || !resp.token) {
          throw new Error(t('home.incomplete'));
        }
        setGuestLink({
          roomId: resp.room_id,
          token: resp.token,
          initialPin: resp.pin,
          initialParticipantId: resp.participant.id,
          initialApprovalState: resp.participant.approval_state,
          initialDisplayName: resp.participant.display_name || myName,
          knownIdentity: true,
          directRemote: true,
          proxyPrefix: probe.proxy_prefix,
          remoteHostLabel: peer.machine_name || peer.hostname || probe.target || target,
          remoteHostOS: probe.health?.host_os || peer.os,
        });
      } catch (err) {
        setApiBasePath('');
        throw err;
      }
    },
    [t],
  );

  // On the local dashboard, first ask the desktop shell to run the session in
  // its own window; anything short of `opened: true` keeps today's in-window flow.
  const handleDirectRemoteAccessPeer = useCallback(
    async (peer: TailnetPeer): Promise<string | undefined> => {
      const target = peer.dns_name || peer.tailnet_ips?.[0];
      if (target && isLoopbackOrigin(window.location)) {
        const label = peer.machine_name || peer.hostname || target;
        // One window per computer: a second click brings the open one forward.
        const open = findLiveRemoteSession(activeSessions.map, target, Date.now());
        if (open) {
          activeSessions.focusSession(open);
          return t('sessionWindow.switchHint', { name: open.label || label });
        }
        // A window just requested for this computer is still starting up.
        const launchKey = `remote:${remoteClaimKey(target) ?? target}`;
        if (!beginLaunch(launchKey)) return t('sessionWindow.switchHint', { name: label });
        const reply = await api.openViewerWindow({ target, label }).catch(() => null);
        const opened = chooseRemoteAccessMode(true, reply) === 'new-window';
        endLaunch(launchKey, opened);
        if (opened) return t('home.opened', { name: label });
      }
      await runDirectRemoteAccess(peer, localDisplayName());
      return undefined;
    },
    [runDirectRemoteAccess, localDisplayName, t, activeSessions, beginLaunch, endLaunch],
  );

  // Opens one of this machine's meeting rooms. On the local dashboard it runs
  // in a dedicated window so the dashboard stays usable; an open window for
  // the room is focused instead of opening a second one; with no desktop shell
  // (browser tab, blocked or unsupported) it runs in this window as before.
  const openRoomSession = useCallback(
    async (roomId: string, shouldAutoShare: boolean, controlParticipantId?: string) => {
      const inWindow = () => {
        setActiveRoomId(roomId);
        setAutoStartShare(shouldAutoShare);
        setView('session');
      };
      const launch = decideSessionLaunch({
        onLoopbackOrigin: isLoopbackOrigin(window.location),
        inSessionWindow: viewerWindow !== null,
        existing: findLiveSession(activeSessions.map, roomId, Date.now()),
      });
      if (launch.kind === 'focus-existing') {
        activeSessions.focusSession(launch.presence);
        // "Allow control" with the room already open: ask that window to
        // share. It checks the grant on the server before it does anything.
        if (shouldAutoShare && controlParticipantId) {
          activeSessions.requestShareForControl(roomId, controlParticipantId);
        }
        return;
      }
      if (launch.kind === 'in-window') {
        inWindow();
        return;
      }
      const launchKey = `room:${roomId}`;
      if (!beginLaunch(launchKey)) {
        // The window is still starting; it shares only if the grant checks out.
        if (shouldAutoShare && controlParticipantId) {
          activeSessions.requestShareForControl(roomId, controlParticipantId);
        }
        return;
      }
      const room = rooms.find((r) => r.id === roomId);
      const label = room?.title?.trim() || room?.host_name?.trim() || '';
      // "Allow control" starts sharing in the new window: native capture needs
      // no gesture there, and the share button stays as the fallback.
      const reply = await api
        .openViewerWindow({
          room_id: roomId,
          label,
          ...(shouldAutoShare ? { auto_share: true } : {}),
        })
        .catch(() => null);
      const opened = chooseRemoteAccessMode(true, reply) === 'new-window';
      endLaunch(launchKey, opened);
      if (!opened) inWindow();
    },
    [activeSessions, beginLaunch, endLaunch, rooms, viewerWindow],
  );

  const closeViewerWindow = useCallback(() => {
    // Let go of the session claims first: if the window refuses to close it
    // falls back to the dashboard, which must not keep blocking new windows.
    releaseClaims();
    setViewerWindow((curr) => (curr ? { phase: 'closing', label: curr.label } : null));
    window.close();
    // Some browsers refuse to close a window; fall back to the normal dashboard.
    window.setTimeout(() => setViewerWindow(null), 300);
  }, [releaseClaims]);

  useEffect(() => {
    if (!startupViewerTicket || viewerStartedRef.current) return;
    viewerStartedRef.current = true;
    let label = '';
    let exchanged = false;
    void (async () => {
      try {
        const ticket = await api.exchangeViewerTicket(startupViewerTicket);
        exchanged = true;
        label = ticket.label || ticket.target;
        if (ticket.room_id) {
          const roomId = ticket.room_id;
          setSessionWindowContext({ dedicated: true, role: 'host', kind: 'room', label, roomId });
          setViewerWindow({ phase: 'connecting', label, roomId });
          if (!(await claimOnce(roomId))) {
            focusOtherSessionWindow(roomId);
            setViewerWindow({ phase: 'duplicate', label, roomId });
            return;
          }
          setWindowClaimed(true);
          setWindowAutoShare(ticket.auto_share === true);
          setViewerWindow({ phase: 'session', label, roomId });
          return;
        }
        if (ticket.join !== undefined) {
          // A meeting join handed over by the dashboard: this window joins.
          const join = parseViewerJoin(ticket.join);
          if (!join) throw new Error(t('home.tryAgain'));
          const presenceTarget = joinPresenceTarget(join);
          setSessionWindowContext({
            dedicated: true,
            role: 'viewer',
            kind: 'join',
            label,
            ...(presenceTarget ? { target: presenceTarget } : {}),
          });
          setViewerWindow({ phase: 'connecting', label });
          // Never join twice: another window may already run this meeting.
          const claimKey = joinClaimKey(join);
          const held = claimKey ? await claimOnce(claimKey) : true;
          const open = held
            ? findOpenJoinSession(readStoredPresence(Date.now()), join, Date.now())
            : undefined;
          if (!held || open) {
            if (open) focusOtherSessionWindow(open);
            if (claimKey) releaseClaim(claimKey);
            setViewerWindow({ phase: 'duplicate', label });
            return;
          }
          // Announce the window (as connecting) while it joins or waits.
          setWindowClaimed(true);
          const status = await api.getTailnetStatus().catch(() => null);
          const knownIdentity = Boolean(
            status?.self_display_name?.trim() || status?.self_login?.trim(),
          );
          const myName = localNameFromStatus(status ?? {});
          if (join.kind === 'target') {
            await connectTargetAs(join.target, join.pin, myName);
          } else if (join.kind === 'tailcat') {
            await connectTailcatAs(
              join.address,
              {
                pin: join.pin,
                roomId: join.roomId,
                token: join.token,
                label: join.hostLabel,
              },
              myName,
            );
          } else {
            setApiBasePath(join.proxyPrefix);
            setGuestLink({
              roomId: join.roomId,
              token: join.token,
              initialPin: join.pin,
              initialDisplayName: join.displayName || (knownIdentity ? myName : undefined),
              knownIdentity: knownIdentity || Boolean(join.displayName),
              proxyPrefix: join.proxyPrefix,
              remoteHostLabel: join.hostLabel || label,
            });
          }
          setViewerWindow({ phase: 'session', label });
          return;
        }
        setSessionWindowContext({
          dedicated: true,
          role: 'viewer',
          kind: 'remote',
          label,
          target: ticket.target,
        });
        setViewerWindow({ phase: 'connecting', label });
        // Claim the computer before connecting: two quick clicks must not
        // create two Remote Access sessions on it.
        const claimKey = remoteClaimKey(ticket.target);
        const held = claimKey ? await claimOnce(claimKey) : true;
        const open = held
          ? findLiveRemoteSession(readStoredPresence(Date.now()), ticket.target, Date.now())
          : undefined;
        if (!held || open) {
          if (open) focusOtherSessionWindow(open);
          if (claimKey) releaseClaim(claimKey);
          setViewerWindow({ phase: 'duplicate', label });
          return;
        }
        setWindowClaimed(true);
        const [peerList, status] = await Promise.all([
          api.getTailnetPeers(),
          api.getTailnetStatus(),
        ]);
        const peer = findViewerPeer(peerList.peers ?? [], ticket.target);
        if (!peer) {
          throw new Error(t('home.missing', { name: label }));
        }
        await runDirectRemoteAccess(peer, localNameFromStatus(status));
        setViewerWindow({ phase: 'session', label });
      } catch (err) {
        const message =
          // Only the ticket exchange's 404 means the window link expired; a
          // join's own 404 keeps its message.
          !exchanged && err instanceof ApiError && err.status === 404
            ? t('home.expired')
            : err instanceof Error
              ? err.message
              : t('home.tryAgain');
        // A failed join gives its claims back, so trying again opens cleanly.
        releaseClaims();
        setViewerWindow({ phase: 'error', label, message });
      }
    })();
  }, [
    claimOnce,
    connectTailcatAs,
    connectTargetAs,
    releaseClaim,
    releaseClaims,
    runDirectRemoteAccess,
    t,
  ]);

  useEffect(() => {
    if (!viewerWindow?.label) return;
    const previous = document.title;
    document.title = viewerDocumentTitle(viewerWindow.label);
    return () => {
      document.title = previous;
    };
  }, [viewerWindow?.label]);

  // In a meeting window the session view handles Back itself (it brings the
  // dashboard forward and keeps the call); onBackHome only arrives once the
  // meeting has ended, so the window closes.
  const windowRoomGone =
    viewerWindow?.phase === 'session' && Boolean(windowRoomId) && roomsLoaded && !activeRoom;
  useEffect(() => {
    if (windowRoomGone) closeViewerWindow();
  }, [windowRoomGone, closeViewerWindow]);

  const handleConnectPeer = useCallback(
    async (peer: TailnetPeer) => {
      const target = peer.dns_name || peer.tailnet_ips?.[0];
      if (!target) {
        throw new Error(t('home.noAddress', { name: peer.hostname }));
      }
      await handleConnectTarget(target, undefined, peer.machine_name || peer.hostname || target);
    },
    [handleConnectTarget, t],
  );

  const [approvingId, setApprovingId] = useState<string | null>(null);
  const [requestError, setRequestError] = useState('');
  const handleQuickApprove = useCallback(
    async (roomId: string, participantId: string, grantInput: boolean) => {
      setRequestError('');
      setApprovingId(participantId);
      try {
        await api.approveParticipant(roomId, {
          participant_id: participantId,
          grant_input: grantInput,
        });
        await loadState();
        await openRoomSession(roomId, grantInput, participantId);
      } catch (err) {
        setRequestError(err instanceof Error ? err.message : t('home.tryAgain'));
      } finally {
        setApprovingId(null);
      }
    },
    [loadState, openRoomSession, t],
  );

  const handleQuickDecline = useCallback(
    async (roomId: string, participantId: string) => {
      setRequestError('');
      setApprovingId(participantId);
      try {
        await api.revokeParticipant(roomId, {
          participant_id: participantId,
          reason: t('home.declined'),
        });
        await loadState();
      } catch (err) {
        setRequestError(err instanceof Error ? err.message : t('home.tryAgain'));
      } finally {
        setApprovingId(null);
      }
    },
    [loadState, t],
  );

  const pendingRequests = rooms
    .filter((room) => !room.closed)
    .flatMap((room) =>
      room.participants
        .filter((p) => p.approval_state === 'pending_approval')
        .map((participant) => ({ room, participant })),
    );

  // "Allow control" given from the dashboard while this meeting window is
  // already open. The request is only a hint: share only when the server
  // confirms that participant is admitted with control, and not twice.
  const shareCheckRef = useRef(false);
  const handleShareForControl = useCallback(
    (roomId: string, participantId: string) => {
      if (!windowRoomId || roomId !== windowRoomId || shareCheckRef.current) return;
      focusThisWindow();
      if (getReportedWindowSession()?.sharing) return;
      shareCheckRef.current = true;
      void api
        .listRooms()
        .then((fresh) => {
          const room = (fresh.rooms ?? []).find((r) => r.id === roomId && !r.closed);
          const who = room?.participants.find((p) => p.id === participantId);
          if (who?.approval_state === 'approved' && who.input_granted) setWindowAutoShare(true);
        })
        .catch(() => {})
        .finally(() => {
          shareCheckRef.current = false;
        });
    },
    [windowRoomId],
  );

  useWindowPresence({
    active:
      windowClaimed && (viewerWindow?.phase === 'connecting' || viewerWindow?.phase === 'session'),
    onShareForControl: windowRoomId ? handleShareForControl : undefined,
  });

  if (viewerWindow?.phase === 'duplicate') {
    return (
      <div className="flex h-dvh w-screen flex-col items-center justify-center gap-4 bg-canvas p-8 text-center text-ink">
        <p className="max-w-md text-sm text-ink-2">{t('sessionWindow.duplicate')}</p>
        <Button onClick={closeViewerWindow}>{t('common.close')}</Button>
      </div>
    );
  }

  if (viewerWindow && viewerWindow.phase !== 'session') {
    return (
      <div className="flex h-dvh w-screen flex-col items-center justify-center gap-4 bg-canvas p-8 text-center text-ink">
        {viewerWindow.phase === 'error' ? (
          <>
            <p data-selectable className="max-w-md break-all text-sm text-danger-text">
              {viewerWindow.message}
            </p>
            <Button onClick={closeViewerWindow}>{t('common.close')}</Button>
          </>
        ) : viewerWindow.phase === 'connecting' ? (
          <p className="text-sm text-ink-2">
            {viewerWindow.label
              ? t('home.connectingTo', { name: viewerWindow.label })
              : t('home.connecting')}
          </p>
        ) : null}
      </div>
    );
  }

  // Tell the session presence hook what this window shows. Dedicated windows
  // set it once when their ticket is exchanged.
  if (!viewerWindow) {
    if (guestLink) {
      setSessionWindowContext({
        dedicated: false,
        role: 'viewer',
        label: guestLink.remoteHostLabel ?? '',
      });
    } else if (view === 'session' && activeRoom) {
      setSessionWindowContext({
        dedicated: false,
        role: 'host',
        label: activeRoom.title?.trim() || activeRoom.host_name?.trim() || '',
      });
    }
  }

  // Guest browser links & in-app Desktop-to-Desktop connections enter the unified Meet + Remote Control studio.
  if (guestLink) {
    return (
      <Suspense fallback={<ViewLoadingFallback />}>
        <GuestJoinView
          roomId={guestLink.roomId}
          token={guestLink.token}
          initialPin={guestLink.initialPin}
          initialParticipantId={guestLink.initialParticipantId}
          initialApprovalState={guestLink.initialApprovalState}
          initialDisplayName={guestLink.initialDisplayName}
          knownIdentity={guestLink.knownIdentity}
          directRemote={guestLink.directRemote}
          remoteHostLabel={guestLink.remoteHostLabel}
          remoteHostOS={guestLink.remoteHostOS}
          onExitGuestMode={() => {
            // Only the window that owns the Tailcat tunnel may close it.
            const ownsTailcat =
              guestLink?.proxyPrefix === '/api/tailcat/proxy' &&
              claimsRef.current.has(TAILCAT_CLAIM_KEY);
            if (guestLink) {
              clearRoomParticipantSessions(guestLink.roomId);
            }
            setApiBasePath('');
            if (ownsTailcat) {
              void api.connectTailcat({ disconnect: true }).catch(() => {});
            }
            releaseClaims();
            window.history.replaceState({}, '', '/');
            setGuestLink(null);
            if (viewerWindow) {
              closeViewerWindow();
            }
          }}
        />
      </Suspense>
    );
  }

  // A dedicated meeting window: the host session for one room, nothing else.
  if (viewerWindow?.phase === 'session' && windowRoomId) {
    if (!activeRoom) return <ViewLoadingFallback />;
    return (
      <div className="flex h-dvh w-screen flex-col overflow-hidden bg-canvas text-ink">
        <Suspense fallback={<ViewLoadingFallback />}>
          <SessionWorkspace
            hostRoom={activeRoom}
            hostHealth={health}
            hostSignal={hostSignal}
            tailnetStatus={tailnetStatus}
            autoStartShare={windowAutoShare}
            onAutoShareHandled={() => setWindowAutoShare(false)}
            onBackHome={closeViewerWindow}
            onRoomsChanged={loadState}
          />
        </Suspense>
      </div>
    );
  }

  // Live Session owns the exact viewport height so nothing ever scrolls the outer desktop window.
  if (view === 'session' && activeRoom) {
    return (
      <div className="flex h-dvh w-screen flex-col overflow-hidden bg-canvas text-ink">
        <Suspense fallback={<ViewLoadingFallback />}>
          <SessionWorkspace
            hostRoom={activeRoom}
            hostHealth={health}
            hostSignal={hostSignal}
            tailnetStatus={tailnetStatus}
            autoStartShare={autoStartShare}
            onAutoShareHandled={() => setAutoStartShare(false)}
            onBackHome={() => setView('home')}
            onRoomsChanged={loadState}
          />
        </Suspense>
      </div>
    );
  }

  const requests =
    !isOffline &&
    pendingRequests.map(({ room, participant }) => (
      <section
        key={participant.id}
        className="flex flex-wrap items-center justify-between gap-3 bg-warn-soft px-5 py-3 text-sm"
      >
        <div className="min-w-0 flex-1 basis-56 [overflow-wrap:anywhere]">
          <p className="font-semibold">{t('home.request', { name: participant.display_name })}</p>
          <p className="text-ink-2">{room.title || room.host_name}</p>
          {participant.tailnet_login && (
            <p data-selectable className="text-ink-2">
              {participant.tailnet_login}
            </p>
          )}
        </div>
        <div className="flex flex-wrap gap-2">
          <Button
            variant="primary"
            disabled={!!approvingId}
            icon={<UserCheck size={16} />}
            onClick={() => void handleQuickApprove(room.id, participant.id, false)}
          >
            {t('home.admit')}
          </Button>
          <Button
            disabled={!!approvingId}
            onClick={() => void handleQuickApprove(room.id, participant.id, true)}
          >
            {t('home.allow')}
          </Button>
          <Button
            variant="ghost"
            disabled={!!approvingId}
            className="text-danger-text!"
            icon={<UserX size={16} />}
            onClick={() => void handleQuickDecline(room.id, participant.id)}
          >
            {t('home.decline')}
          </Button>
        </div>
      </section>
    ));
  return (
    <Suspense fallback={<ViewLoadingFallback />}>
      <HomeView
        page={view === 'session' ? 'home' : view}
        onNavigate={setView}
        requests={
          <>
            <ActiveCallBanner
              sessions={activeSessions.sessions}
              onReturn={(session) => activeSessions.focusSession(session)}
            />
            {requests}
            {requestError && (
              <div
                role="alert"
                className="flex items-center gap-3 bg-danger-soft px-5 py-2 text-danger-text"
              >
                <p data-selectable className="min-w-0 flex-1 [overflow-wrap:anywhere]">
                  {requestError}
                </p>
                <Button onClick={() => setRequestError('')}>{t('common.close')}</Button>
              </div>
            )}
          </>
        }
        activeRoom={activeRoom}
        pendingTotal={pendingTotal}
        settings={
          <Suspense fallback={<ViewLoadingFallback />}>
            <SettingsPanel
              health={error ? null : health}
              tailnetStatus={error ? null : tailnetStatus}
              auditLogs={auditLogs}
              onRefreshHost={loadState}
            />
          </Suspense>
        }
        health={health}
        tailnetStatus={tailnetStatus}
        peers={peers}
        savedTailcatHosts={savedTailcatHosts}
        rooms={rooms}
        error={error}
        onRefresh={loadState}
        onOpenSession={(roomId, shouldAutoShare) => {
          void openRoomSession(roomId, Boolean(shouldAutoShare));
        }}
        onOpenJoinModal={() => setJoinModalOpen(true)}
        onConnectPeer={handleConnectPeer}
        onDirectRemotePeer={handleDirectRemoteAccessPeer}
        onConnectTailcat={handleConnectTailcat}
        onRemoveSavedTailcat={(addr) => setSavedTailcatHosts(removeSavedTailcatHost(addr))}
      >
        {joinModalOpen && (
          <Suspense fallback={null}>
            <JoinSessionModal
              hasLocalAgent={!isOffline}
              displayName={localDisplayName()}
              onClose={() => setJoinModalOpen(false)}
              onResolved={(result) => void handleJoinResolved(result)}
              onConnectTarget={async (target, pin) => {
                await handleConnectTarget(target, pin);
                setJoinModalOpen(false);
              }}
              onConnectTailcat={async (addr, opts) => {
                await handleConnectTailcat(addr, opts);
                setJoinModalOpen(false);
              }}
            />
          </Suspense>
        )}
      </HomeView>
    </Suspense>
  );
}
export default App;
