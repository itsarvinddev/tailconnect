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
import type { JoinModalResult } from './features/home/JoinSessionModal';
import { ApiError, api } from './lib/api';
import { t as translate, useHostI18n, useI18n } from './lib/i18n';
import { clearRoomParticipantSessions } from './lib/participantSession';
import { parseJoinTarget, setApiBasePath } from './lib/remoteTarget';
import {
  loadSavedTailcatHosts,
  removeSavedTailcatHost,
  type SavedTailcatHost,
  upsertSavedTailcatHost,
} from './lib/savedTailcat';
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

type ViewerWindowState =
  | { phase: 'connecting'; label: string }
  | { phase: 'error'; label: string; message: string }
  | { phase: 'session'; label: string }
  | { phase: 'closing'; label: string };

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

  const [view, setView] = useState<ViewKey>('home');
  const [activeRoomId, setActiveRoomId] = useState<string | null>(null);
  const [autoStartShare, setAutoStartShare] = useState(false);

  const [health, setHealth] = useState<HealthResponse | null>(null);
  const [tailnetStatus, setTailnetStatus] = useState<TailnetStatusResponse | null>(null);
  const [peers, setPeers] = useState<TailnetPeer[]>([]);
  const [savedTailcatHosts, setSavedTailcatHosts] = useState<SavedTailcatHost[]>(() =>
    loadSavedTailcatHosts(),
  );
  const [rooms, setRooms] = useState<Room[]>([]);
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

  const activeRoom =
    rooms.find((r) => r.id === activeRoomId && !r.closed) ?? rooms.find((r) => !r.closed);

  // Single non-colliding presence WebSocket for p_host so knock notifications arrive instantly.
  const primaryRoomId = activeRoom?.id ?? '';
  const primaryRoomToken = activeRoom?.token ?? '';
  // A viewer window never shows the host dashboard, so it must not hold the host presence socket.
  const inViewerWindow = viewerWindow !== null;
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

  const handleJoinResolved = useCallback(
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

  // Zero-account seamless in-app Tailcat P2P connect:
  // Connects over WireGuard + loopback TURN proxy and automatically picks:
  //  - 1-click unattended remote access (when the remote host enabled unattended self-machine mode), or
  //  - Safe Guest Approval knock / PIN join (default when connecting with strangers).
  const handleConnectTailcat = useCallback(
    async (
      address: string,
      opts?: { pin?: string; roomId?: string; token?: string; label?: string },
    ) => {
      const cleanAddr = address.trim();
      if (!cleanAddr) {
        throw new Error(t('host.tailcatInvalidAddress'));
      }
      const tunnel = await api.connectTailcat({ address: cleanAddr });
      const proxyPrefix = tunnel.proxy_prefix || '/api/tailcat/proxy';
      const myName = localDisplayName();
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
        void api.connectTailcat({ disconnect: true }).catch(() => {});
        throw err;
      }
    },
    [localDisplayName, t],
  );

  // TeamViewer-style direct in-app connection to any Tailnet machine, Host+PIN, or Tailcat tc... code.
  // Never opens an external browser tab — connects straight inside TailAssist via
  // the local WireGuard proxy (/api/remote/... or /api/tailcat/proxy/...).
  const handleConnectTarget = useCallback(
    async (target: string, pin?: string) => {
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
      const probe = await api.probeRemoteHost(cleanTarget);
      if (!probe.reachable || !probe.proxy_prefix) {
        throw new Error(
          [t('home.unreachable', { name: cleanTarget }), probe.error].filter(Boolean).join(' '),
        );
      }

      const myName = localDisplayName();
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
    [handleConnectTailcat, localDisplayName, t],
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
        const reply = await api.openViewerWindow({ target, label }).catch(() => null);
        if (chooseRemoteAccessMode(true, reply) === 'new-window') {
          return t('home.opened', { name: label });
        }
      }
      await runDirectRemoteAccess(peer, localDisplayName());
      return undefined;
    },
    [runDirectRemoteAccess, localDisplayName, t],
  );

  const closeViewerWindow = useCallback(() => {
    setViewerWindow((curr) => (curr ? { phase: 'closing', label: curr.label } : null));
    window.close();
    // Some browsers refuse to close a window; fall back to the normal dashboard.
    window.setTimeout(() => setViewerWindow(null), 300);
  }, []);

  useEffect(() => {
    if (!startupViewerTicket || viewerStartedRef.current) return;
    viewerStartedRef.current = true;
    let label = '';
    void (async () => {
      try {
        const ticket = await api.exchangeViewerTicket(startupViewerTicket);
        label = ticket.label || ticket.target;
        setViewerWindow({ phase: 'connecting', label });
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
          err instanceof ApiError && err.status === 404
            ? t('home.expired')
            : err instanceof Error
              ? err.message
              : t('home.tryAgain');
        setViewerWindow({ phase: 'error', label, message });
      }
    })();
  }, [runDirectRemoteAccess, t]);

  useEffect(() => {
    if (!viewerWindow?.label) return;
    const previous = document.title;
    document.title = viewerDocumentTitle(viewerWindow.label);
    return () => {
      document.title = previous;
    };
  }, [viewerWindow?.label]);

  const handleConnectPeer = useCallback(
    async (peer: TailnetPeer) => {
      const target = peer.dns_name || peer.tailnet_ips?.[0];
      if (!target) {
        throw new Error(t('home.noAddress', { name: peer.hostname }));
      }
      await handleConnectTarget(target);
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
        setActiveRoomId(roomId);
        setAutoStartShare(grantInput);
        setView('session');
      } catch (err) {
        setRequestError(err instanceof Error ? err.message : t('home.tryAgain'));
      } finally {
        setApprovingId(null);
      }
    },
    [loadState, t],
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
            const wasTailcat = guestLink?.proxyPrefix === '/api/tailcat/proxy';
            if (guestLink) {
              clearRoomParticipantSessions(guestLink.roomId);
            }
            setApiBasePath('');
            if (wasTailcat) {
              void api.connectTailcat({ disconnect: true }).catch(() => {});
            }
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
          setActiveRoomId(roomId);
          setAutoStartShare(Boolean(shouldAutoShare));
          setView('session');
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
              onResolved={handleJoinResolved}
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
