import type {
  ApprovalState,
  AuditLogEntry,
  HealthResponse,
  Room,
  SignalEnvelope,
  TailnetPeer,
  TailnetStatusResponse,
} from '@tailassist/protocol';
import { Monitor, Radio, Settings, UserCheck, UserX } from 'lucide-react';
import { lazy, Suspense, useCallback, useEffect, useRef, useState } from 'react';
import { TailAssistLogo } from './components/BrandLogo';
import { MacControlLimit } from './components/capture/MacControlLimit';
import { ThemeSwitcher } from './components/ThemeSwitcher';
import type { JoinModalResult } from './features/home/JoinSessionModal';
import { ApiError, api } from './lib/api';
import { macControlLimit } from './lib/hostServices';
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
  return (
    <div className="flex flex-1 items-center justify-center bg-canvas p-8 text-xs text-ink-3">
      Loading workspace…
    </div>
  );
}

type ViewKey = 'home' | 'session' | 'settings';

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
  return 'Remote Peer';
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
      setError(
        err instanceof Error
          ? `TailAssist agent unreachable (${err.message}).`
          : 'TailAssist agent unreachable.',
      );
    }
  }, [guestLink]);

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
    rooms.find((r) => r.id === activeRoomId) ?? (rooms.length > 0 ? rooms[0] : null);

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

  const pendingTotal = rooms.reduce((sum, room) => sum + room.pending_count, 0);
  const controllablePeers = peers.filter((p) => !p.is_current_machine && Boolean(p.is_tailassist));
  const onlinePeerCount = controllablePeers.filter((p) => p.online).length;

  const isOffline = health?.status !== 'ok';
  const controlLimit = macControlLimit(health?.input_backend, health?.input_ready);
  const needsLogin = tailnetStatus?.mode === 'tailnet' && !tailnetStatus.ready;

  const nodeLabel = isOffline
    ? 'Agent offline'
    : needsLogin
      ? 'Sign in needed'
      : tailnetStatus?.magic_dns_name || tailnetStatus?.hostname || 'Local mode';

  const nodeSub = isOffline
    ? 'Reconnect host daemon'
    : tailnetStatus?.tailnet_ips?.[0]
      ? `${tailnetStatus.tailnet_ips[0]} · ${tailnetStatus.funnel_active ? 'Funnel' : 'P2P'}`
      : tailnetStatus?.mode === 'dev-local'
        ? '127.0.0.1 · Local'
        : (health?.host_os ?? 'host');

  const dotTone = isOffline ? 'bg-danger' : needsLogin ? 'bg-warn' : 'bg-live';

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
        throw new Error('Enter a valid tc… Tailcat P2P address.');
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
          'Tailcat Computer';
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
          throw new Error('Remote Tailcat host returned an incomplete session response.');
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
    [localDisplayName],
  );

  // TeamViewer-style direct in-app connection to any Tailnet machine, Host+PIN, or Tailcat tc... code.
  // Never opens an external browser tab — connects straight inside TailAssist via
  // the local WireGuard proxy (/api/remote/... or /api/tailcat/proxy/...).
  const handleConnectTarget = useCallback(
    async (target: string, pin?: string) => {
      const cleanTarget = target.trim();
      if (!cleanTarget) {
        throw new Error('Enter a partner tc… code, Tailscale address, IP, or invite link.');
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
          probe.error
            ? `Could not reach ${cleanTarget} (${probe.error}). Make sure TailAssist is open on that computer.`
            : `TailAssist is not running on ${cleanTarget}. Open TailAssist on that computer first.`,
        );
      }

      const myName = localDisplayName();
      const cleanPin = (pin ?? '').replace(/\D/g, '');
      const remoteMode =
        probe.health && typeof probe.health.mode === 'string' ? probe.health.mode : '';
      if (remoteMode === 'guest_funnel' && cleanPin.length !== 6) {
        throw new Error(
          'This remote computer is reachable via public Tailscale Funnel. Enter its 6-digit Session PIN or paste the full invite link to join.',
        );
      }
      setApiBasePath(probe.proxy_prefix);
      try {
        const resp =
          cleanPin.length === 6
            ? await api.joinByPIN({ pin: cleanPin, display_name: myName })
            : await api.directConnect({ display_name: myName });
        if (!resp.room_id || !resp.token) {
          throw new Error('Remote host returned an incomplete session response.');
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
    [handleConnectTailcat, localDisplayName],
  );

  // One-click Direct Remote Access to any of your OWN Tailscale devices:
  // skips meeting lobby, skips PIN, skips approval prompt, starts screen share
  // & remote control immediately, and shows the floating hideable HUD on the controlled screen.
  const runDirectRemoteAccess = useCallback(async (peer: TailnetPeer, myName: string) => {
    const target = peer.dns_name || peer.tailnet_ips?.[0];
    if (!target) {
      throw new Error(`No reachable Tailscale address for ${peer.hostname}.`);
    }
    const probe = await api.probeRemoteHost(target);
    if (!probe.reachable || !probe.proxy_prefix) {
      throw new Error(
        probe.error
          ? `Could not reach ${peer.hostname} (${probe.error}). Make sure TailAssist is open on that computer.`
          : `TailAssist is not running on ${peer.hostname}. Open TailAssist on that computer first.`,
      );
    }
    setApiBasePath(probe.proxy_prefix);
    try {
      const resp = await api.directRemoteAccess({
        display_name: myName,
        direct_remote: true,
      });
      if (!resp.room_id || !resp.token) {
        throw new Error('Remote device returned an incomplete session response.');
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
  }, []);

  // On the local dashboard, first ask the desktop shell to run the session in
  // its own window; anything short of `opened: true` keeps today's in-window flow.
  const handleDirectRemoteAccessPeer = useCallback(
    async (peer: TailnetPeer): Promise<string | undefined> => {
      const target = peer.dns_name || peer.tailnet_ips?.[0];
      if (target && isLoopbackOrigin(window.location)) {
        const label = peer.machine_name || peer.hostname || target;
        const reply = await api.openViewerWindow({ target, label }).catch(() => null);
        if (chooseRemoteAccessMode(true, reply) === 'new-window') {
          return `Opened ${label} in a new window`;
        }
      }
      await runDirectRemoteAccess(peer, localDisplayName());
      return undefined;
    },
    [runDirectRemoteAccess, localDisplayName],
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
          throw new Error(`${label} is no longer one of your tailnet devices.`);
        }
        await runDirectRemoteAccess(peer, localNameFromStatus(status));
        setViewerWindow({ phase: 'session', label });
      } catch (err) {
        const message =
          err instanceof ApiError && err.status === 404
            ? 'This window link has expired. Close it and choose Remote Access again.'
            : err instanceof Error
              ? err.message
              : 'Unable to start remote access.';
        setViewerWindow({ phase: 'error', label, message });
      }
    })();
  }, [runDirectRemoteAccess]);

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
        throw new Error(`No reachable Tailscale address for ${peer.hostname}.`);
      }
      await handleConnectTarget(target);
    },
    [handleConnectTarget],
  );

  const [approvingId, setApprovingId] = useState<string | null>(null);
  const handleQuickApprove = useCallback(
    async (roomId: string, participantId: string, grantInput: boolean) => {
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
        setError(err instanceof Error ? err.message : 'Unable to approve incoming request');
      } finally {
        setApprovingId(null);
      }
    },
    [loadState],
  );

  const handleQuickDecline = useCallback(
    async (roomId: string, participantId: string) => {
      setApprovingId(participantId);
      try {
        await api.revokeParticipant(roomId, {
          participant_id: participantId,
          reason: 'Declined by host',
        });
        await loadState();
      } catch (err) {
        setError(err instanceof Error ? err.message : 'Unable to decline request');
      } finally {
        setApprovingId(null);
      }
    },
    [loadState],
  );

  const pendingRequests = rooms.flatMap((room) =>
    room.participants
      .filter((p) => p.approval_state === 'pending_approval')
      .map((participant) => ({ room, participant })),
  );

  if (viewerWindow && viewerWindow.phase !== 'session') {
    return (
      <div className="flex h-dvh w-screen flex-col items-center justify-center gap-4 bg-canvas p-8 text-center text-ink">
        {viewerWindow.phase === 'error' ? (
          <>
            <p className="max-w-md text-sm text-danger-text">{viewerWindow.message}</p>
            <button
              type="button"
              onClick={closeViewerWindow}
              className="ta-control-shadow inline-flex h-8 items-center rounded-md border border-line-strong bg-surface px-3 text-xs font-medium text-ink transition hover:bg-surface-hover"
            >
              Close
            </button>
          </>
        ) : viewerWindow.phase === 'connecting' ? (
          <p className="text-sm text-ink-2">
            {viewerWindow.label ? `Connecting to ${viewerWindow.label}…` : 'Connecting…'}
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

  return (
    <div className="flex h-dvh w-screen flex-col overflow-hidden bg-canvas text-ink md:grid md:grid-cols-[224px_minmax(0,1fr)]">
      {/* Mobile Top Bar */}
      <header className="sticky top-0 z-20 flex items-center justify-between gap-2 border-b border-line bg-rail px-3.5 py-2.5 md:hidden">
        <div className="flex min-w-0 items-center gap-2">
          <TailAssistLogo size={24} className="shrink-0" />
          <span className="text-sm font-semibold tracking-tight text-ink">TailAssist</span>
          <span className={`h-1.5 w-1.5 shrink-0 rounded-full ${dotTone}`} />
        </div>

        <div className="flex items-center gap-1">
          <button
            type="button"
            onClick={() => setView('home')}
            className={`inline-flex h-7 items-center gap-1.5 rounded-md px-2.5 text-xs font-medium transition ${
              view === 'home' ? 'bg-surface-active text-ink' : 'text-ink-2 hover:bg-surface'
            }`}
          >
            <Monitor className="h-3.5 w-3.5" />
            Devices
          </button>
          {activeRoom && (
            <button
              type="button"
              onClick={() => setView('session')}
              className="inline-flex h-7 items-center gap-1.5 rounded-md bg-accent-soft px-2.5 text-xs font-medium text-accent-text"
            >
              <Radio className="h-3.5 w-3.5" />
              Live
              {pendingTotal > 0 && (
                <span className="rounded-full bg-warn px-1.5 text-[10px] font-bold text-black">
                  {pendingTotal}
                </span>
              )}
            </button>
          )}
          <button
            type="button"
            aria-label="Settings"
            onClick={() => setView('settings')}
            className={`inline-flex h-7 items-center justify-center rounded-md px-2 text-xs font-medium transition ${
              view === 'settings' ? 'bg-surface-active text-ink' : 'text-ink-2 hover:bg-surface'
            }`}
          >
            <Settings className="h-3.5 w-3.5" />
          </button>
          <ThemeSwitcher compact />
        </div>
      </header>

      {/* Desktop Left Navigation Rail */}
      <aside className="hidden h-full overflow-y-auto border-r border-line bg-rail md:flex md:flex-col md:justify-between md:p-3">
        <div className="space-y-4">
          <div className="flex items-center justify-between px-2 pt-1">
            <div className="flex items-center gap-2.5">
              <TailAssistLogo size={24} className="shrink-0" />
              <span className="text-[14px] font-semibold tracking-tight text-ink">TailAssist</span>
            </div>
            {health?.version && (
              <span className="font-mono text-[10.5px] text-ink-3">{health.version}</span>
            )}
          </div>

          <nav className="space-y-0.5" aria-label="Primary navigation">
            <button
              type="button"
              onClick={() => setView('home')}
              className={`flex h-8 w-full items-center justify-between rounded-md px-2.5 text-[13px] font-medium transition ${
                view === 'home'
                  ? 'bg-surface-active text-ink'
                  : 'text-ink-2 hover:bg-surface hover:text-ink'
              }`}
            >
              <span className="flex items-center gap-2.5">
                <Monitor
                  className={`h-4 w-4 ${view === 'home' ? 'text-accent-text' : 'text-ink-3'}`}
                />
                Devices
              </span>
              <span className="font-mono text-[11px] text-ink-3">
                {peers.length > 0 ? peers.length : onlinePeerCount}
              </span>
            </button>

            {activeRoom && (
              <button
                type="button"
                onClick={() => setView('session')}
                className="flex h-8 w-full items-center justify-between rounded-md px-2.5 text-[13px] font-medium text-ink-2 transition hover:bg-surface hover:text-ink"
              >
                <span className="flex items-center gap-2.5">
                  <Radio className="h-4 w-4 text-live" />
                  Live Meeting
                </span>
                {pendingTotal > 0 ? (
                  <span className="rounded-full bg-warn-soft px-1.5 py-0.5 font-mono text-[10px] font-semibold text-warn-text">
                    {pendingTotal}
                  </span>
                ) : (
                  <span className="h-1.5 w-1.5 rounded-full bg-live" />
                )}
              </button>
            )}

            <button
              type="button"
              onClick={() => setView('settings')}
              className={`flex h-8 w-full items-center justify-between rounded-md px-2.5 text-[13px] font-medium transition ${
                view === 'settings'
                  ? 'bg-surface-active text-ink'
                  : 'text-ink-2 hover:bg-surface hover:text-ink'
              }`}
            >
              <span className="flex items-center gap-2.5">
                <Settings
                  className={`h-4 w-4 ${view === 'settings' ? 'text-accent-text' : 'text-ink-3'}`}
                />
                Settings
              </span>
            </button>
          </nav>

          <div className="border-t border-line pt-3">
            <p className="px-2.5 pb-1.5 text-[11px] font-medium text-ink-3">Host Health</p>
            <button
              type="button"
              onClick={() => setView('settings')}
              className="flex h-8 w-full items-center justify-between rounded-md px-2.5 text-[12.5px] font-medium text-ink-2 transition hover:bg-surface hover:text-ink"
            >
              <span className="flex items-center gap-2">
                <span
                  className={`h-1.5 w-1.5 rounded-full ${
                    isOffline
                      ? 'bg-danger'
                      : controlLimit || health?.input_ready === false
                        ? 'bg-warn'
                        : 'bg-live'
                  }`}
                />
                {isOffline ? (
                  'Unreachable'
                ) : controlLimit ? (
                  <MacControlLimit limit={controlLimit} />
                ) : health?.input_ready === false ? (
                  'Setup needed'
                ) : (
                  'Host ready'
                )}
              </span>
              {health?.host_os && (
                <span className="font-mono text-[10.5px] text-ink-3">{health.host_os}</span>
              )}
            </button>
          </div>
        </div>

        <div className="space-y-3 border-t border-line pt-3">
          <div className="px-1">
            <ThemeSwitcher className="w-full justify-between" />
          </div>

          <div className="space-y-0.5 px-1.5">
            <div className="flex items-center gap-2 text-xs font-medium text-ink">
              <span className={`h-1.5 w-1.5 shrink-0 rounded-full ${dotTone}`} />
              <span className="truncate">{nodeLabel}</span>
            </div>
            <p className="truncate pl-3.5 font-mono text-[11px] text-ink-3">{nodeSub}</p>
          </div>
        </div>
      </aside>

      {/* Main Workbench Pane */}
      <main className="flex min-h-0 min-w-0 flex-1 flex-col overflow-y-auto bg-canvas">
        {/* Global Incoming Meeting Join Request Banner */}
        {pendingRequests.length > 0 && (
          <div className="divide-y divide-line border-b border-warn/40 bg-warn-soft/80">
            {pendingRequests.map(({ room, participant }) => (
              <div
                key={participant.id}
                className="flex flex-wrap items-center justify-between gap-3 px-6 py-3 text-xs"
              >
                <div className="flex items-center gap-2.5">
                  <span className="h-2 w-2 animate-pulse rounded-full bg-warn" />
                  <div>
                    <span className="font-semibold text-ink">{participant.display_name}</span>{' '}
                    <span className="text-ink-2">wants to join your meeting</span>
                    {participant.tailnet_login && (
                      <span className="ml-1.5 font-mono text-[11px] text-ink-3">
                        ({participant.tailnet_login})
                      </span>
                    )}
                  </div>
                </div>
                <div className="flex items-center gap-2">
                  <button
                    type="button"
                    disabled={approvingId === participant.id}
                    onClick={() => void handleQuickApprove(room.id, participant.id, true)}
                    className="ta-primary-shadow inline-flex h-8 items-center gap-1.5 rounded-md bg-accent px-3 text-xs font-medium text-accent-ink transition hover:bg-accent-hover disabled:opacity-50"
                  >
                    <UserCheck className="h-3.5 w-3.5" />
                    Allow Control
                  </button>
                  <button
                    type="button"
                    disabled={approvingId === participant.id}
                    onClick={() => void handleQuickApprove(room.id, participant.id, false)}
                    className="ta-control-shadow inline-flex h-8 items-center gap-1.5 rounded-md border border-line-strong bg-surface px-3 text-xs font-medium text-ink transition hover:bg-surface-hover disabled:opacity-50"
                  >
                    Admit (View Only)
                  </button>
                  <button
                    type="button"
                    disabled={approvingId === participant.id}
                    onClick={() => void handleQuickDecline(room.id, participant.id)}
                    className="inline-flex h-8 items-center gap-1 rounded-md px-2.5 text-xs font-medium text-danger-text transition hover:bg-danger-soft disabled:opacity-50"
                  >
                    <UserX className="h-3.5 w-3.5" />
                    Decline
                  </button>
                </div>
              </div>
            ))}
          </div>
        )}

        {view === 'settings' ? (
          <Suspense fallback={<ViewLoadingFallback />}>
            <SettingsPanel
              health={health}
              tailnetStatus={tailnetStatus}
              auditLogs={auditLogs}
              onRefreshHost={loadState}
            />
          </Suspense>
        ) : (
          <Suspense fallback={<ViewLoadingFallback />}>
            <HomeView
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
              onConnectTarget={handleConnectTarget}
              onConnectTailcat={handleConnectTailcat}
              onRemoveSavedTailcat={(addr) => setSavedTailcatHosts(removeSavedTailcatHost(addr))}
              onResolveJoin={handleJoinResolved}
            />
          </Suspense>
        )}
      </main>

      {joinModalOpen && (
        <Suspense fallback={null}>
          <JoinSessionModal
            hasLocalAgent={!isOffline}
            displayName={localDisplayName()}
            onClose={() => setJoinModalOpen(false)}
            onResolved={handleJoinResolved}
            onConnectTailcat={async (addr, opts) => {
              setJoinModalOpen(false);
              await handleConnectTailcat(addr, opts);
            }}
          />
        </Suspense>
      )}
    </div>
  );
}

export default App;
