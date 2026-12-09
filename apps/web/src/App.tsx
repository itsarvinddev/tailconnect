import type {
  AuditLogEntry,
  HealthResponse,
  Room,
  SignalEnvelope,
  TailnetPeer,
  TailnetStatusResponse,
} from '@tailassist/protocol';
import { Home, Monitor, Settings, Shield } from 'lucide-react';
import { useCallback, useEffect, useRef, useState } from 'react';
import { GuestJoinView } from './features/guest/GuestJoinView';
import { HomeView } from './features/home/HomeView';
import { SessionWorkspace } from './features/session/SessionWorkspace';
import { SettingsPanel } from './features/settings/SettingsPanel';
import { api } from './lib/api';
import { SignalingSocket } from './lib/ws';

type ViewKey = 'home' | 'session' | 'settings';

export function App() {
  const [guestLink, setGuestLink] = useState<{ roomId: string; token: string } | null>(() => {
    const params = new URLSearchParams(window.location.search);
    const roomId = params.get('room')?.trim();
    const token = params.get('token')?.trim();
    return roomId && token ? { roomId, token } : null;
  });

  const [view, setView] = useState<ViewKey>('home');
  const [activeRoomId, setActiveRoomId] = useState<string | null>(null);
  const [autoStartShare, setAutoStartShare] = useState(false);

  const [health, setHealth] = useState<HealthResponse | null>(null);
  const [tailnetStatus, setTailnetStatus] = useState<TailnetStatusResponse | null>(null);
  const [peers, setPeers] = useState<TailnetPeer[]>([]);
  const [rooms, setRooms] = useState<Room[]>([]);
  const [auditLogs, setAuditLogs] = useState<AuditLogEntry[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [hostSignal, setHostSignal] = useState<{ seq: number; env: SignalEnvelope } | null>(null);
  const hostSignalSeqRef = useRef(0);

  const loadState = useCallback(async () => {
    try {
      if (guestLink) {
        const h = await api.getHealth();
        setHealth(h);
        setError(null);
        return;
      }
      const [h, r, ts, p, audit] = await Promise.all([
        api.getHealth(),
        api.listRooms(),
        api.getTailnetStatus(),
        api.getTailnetPeers(),
        api.getAuditLogs(20),
      ]);
      setHealth(h);
      setRooms(r.rooms ?? []);
      setTailnetStatus(ts);
      setPeers(p.peers ?? []);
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
    }, 6000);
    return () => window.clearInterval(timer);
  }, [loadState, guestLink]);

  const activeRoom =
    rooms.find((r) => r.id === activeRoomId) ?? (rooms.length > 0 ? rooms[0] : null);

  // Single non-colliding presence WebSocket for p_host so knock notifications arrive instantly.
  const primaryRoomId = activeRoom?.id ?? '';
  const primaryRoomToken = activeRoom?.token ?? '';
  useEffect(() => {
    if (guestLink || !primaryRoomId || !primaryRoomToken) return;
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
          env.type === 'permission_update'
        ) {
          hostSignalSeqRef.current += 1;
          setHostSignal({ seq: hostSignalSeqRef.current, env });
        }
      },
    });
    sock.connect();
    return () => sock.close();
  }, [guestLink, primaryRoomId, primaryRoomToken, loadState]);

  const pendingTotal = rooms.reduce((sum, room) => sum + room.pending_count, 0);

  const statusLabel =
    health?.status !== 'ok'
      ? 'Offline'
      : tailnetStatus?.mode === 'tailnet' && !tailnetStatus.ready
        ? 'Sign in needed'
        : tailnetStatus?.magic_dns_name
          ? tailnetStatus.magic_dns_name
          : 'Local mode';

  const statusTone =
    health?.status !== 'ok'
      ? 'border-rose-500/30 bg-rose-500/10 text-rose-300'
      : tailnetStatus?.mode === 'tailnet' && !tailnetStatus.ready
        ? 'border-amber-500/30 bg-amber-500/10 text-amber-300'
        : 'border-emerald-500/30 bg-emerald-500/10 text-emerald-300';

  const statusDot =
    health?.status !== 'ok'
      ? 'bg-rose-400'
      : tailnetStatus?.mode === 'tailnet' && !tailnetStatus.ready
        ? 'bg-amber-400'
        : 'bg-emerald-400';

  return (
    <div className="min-h-screen bg-slate-950 text-slate-100">
      <header className="sticky top-0 z-20 border-b border-slate-800/80 bg-slate-950/90 backdrop-blur">
        <div className="mx-auto flex max-w-6xl items-center justify-between gap-3 px-4 py-3 sm:px-6">
          <div className="flex min-w-0 items-center gap-3">
            <div className="flex h-8 w-8 shrink-0 items-center justify-center rounded-xl bg-sky-500/15 ring-1 ring-sky-500/40">
              <Shield className="h-4 w-4 text-sky-400" />
            </div>
            <span className="text-sm font-bold tracking-tight text-white">TailAssist</span>
            <span
              className={`hidden items-center gap-1.5 truncate rounded-full border px-2.5 py-0.5 text-xs font-medium sm:inline-flex ${statusTone}`}
            >
              <span className={`h-1.5 w-1.5 shrink-0 rounded-full ${statusDot}`} />
              <span className="truncate">{statusLabel}</span>
            </span>
          </div>

          {!guestLink && (
            <nav className="flex items-center gap-1">
              <button
                type="button"
                onClick={() => setView('home')}
                className={`inline-flex items-center gap-1.5 rounded-xl px-3 py-1.5 text-xs font-medium transition ${
                  view === 'home'
                    ? 'bg-slate-800 text-white'
                    : 'text-slate-400 hover:bg-slate-900 hover:text-slate-200'
                }`}
              >
                <Home className="h-3.5 w-3.5" />
                Home
              </button>

              {activeRoom && (
                <button
                  type="button"
                  onClick={() => setView('session')}
                  className={`inline-flex items-center gap-1.5 rounded-xl px-3 py-1.5 text-xs font-medium transition ${
                    view === 'session'
                      ? 'bg-sky-500/20 text-sky-200 ring-1 ring-sky-500/40'
                      : 'text-slate-300 hover:bg-slate-900 hover:text-white'
                  }`}
                >
                  <Monitor className="h-3.5 w-3.5" />
                  Live Session
                  {pendingTotal > 0 && (
                    <span className="rounded-full bg-amber-400 px-1.5 py-0.5 text-[10px] font-bold text-slate-950">
                      {pendingTotal}
                    </span>
                  )}
                </button>
              )}

              <button
                type="button"
                aria-label="Settings"
                onClick={() => setView('settings')}
                className={`inline-flex items-center gap-1.5 rounded-xl px-2.5 py-1.5 text-xs font-medium transition ${
                  view === 'settings'
                    ? 'bg-slate-800 text-white'
                    : 'text-slate-400 hover:bg-slate-900 hover:text-slate-200'
                }`}
              >
                <Settings className="h-3.5 w-3.5" />
                <span className="hidden sm:inline">Settings</span>
              </button>
            </nav>
          )}
        </div>
      </header>

      <main className="mx-auto max-w-6xl px-4 py-5 sm:px-6">
        {guestLink ? (
          <GuestJoinView
            roomId={guestLink.roomId}
            token={guestLink.token}
            onExitGuestMode={() => {
              window.history.replaceState({}, '', '/');
              setGuestLink(null);
            }}
          />
        ) : view === 'session' && activeRoom ? (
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
        ) : view === 'settings' ? (
          <SettingsPanel
            health={health}
            tailnetStatus={tailnetStatus}
            auditLogs={auditLogs}
            onRefreshHost={loadState}
          />
        ) : (
          <HomeView
            health={health}
            tailnetStatus={tailnetStatus}
            peers={peers}
            rooms={rooms}
            error={error}
            onRefresh={loadState}
            onOpenSession={(roomId, shouldAutoShare) => {
              setActiveRoomId(roomId);
              setAutoStartShare(Boolean(shouldAutoShare));
              setView('session');
            }}
          />
        )}
      </main>
    </div>
  );
}

export default App;
