import type {
  AuditLogEntry,
  HealthResponse,
  Room,
  TailnetPeer,
  TailnetStatusResponse,
} from '@tailassist/protocol';
import {
  FolderSync,
  LayoutDashboard,
  MessageSquare,
  Monitor,
  Settings,
  Shield,
  Users,
} from 'lucide-react';
import { useCallback, useEffect, useState } from 'react';
import { ChatPanel } from './features/chat/ChatPanel';
import { FilesPanel } from './features/files/FilesPanel';
import { GuestJoinView } from './features/guest/GuestJoinView';
import { HostDashboard } from './features/host/HostDashboard';
import { MeetGridPanel } from './features/meet/MeetGridPanel';
import { RemoteSessionPanel } from './features/session/RemoteSessionPanel';
import { SettingsPanel } from './features/settings/SettingsPanel';
import { api } from './lib/api';
import { SignalingSocket, type SignalingSocketState } from './lib/ws';

type TabKey = 'host' | 'session' | 'meet' | 'chat' | 'files' | 'settings';

const NAV_TABS: Array<{ key: TabKey; label: string; icon: typeof LayoutDashboard }> = [
  { key: 'host', label: 'Host Dashboard', icon: LayoutDashboard },
  { key: 'session', label: 'Remote Desktop', icon: Monitor },
  { key: 'meet', label: 'Meet (Mini-SFU)', icon: Users },
  { key: 'chat', label: 'Chat', icon: MessageSquare },
  { key: 'files', label: 'Files', icon: FolderSync },
  { key: 'settings', label: 'Settings', icon: Settings },
];

export function App() {
  const [guestLink, setGuestLink] = useState<{ roomId: string; token: string } | null>(() => {
    const params = new URLSearchParams(window.location.search);
    const roomId = params.get('room')?.trim();
    const token = params.get('token')?.trim();
    return roomId && token ? { roomId, token } : null;
  });
  const [activeTab, setActiveTab] = useState<TabKey>('host');
  const [health, setHealth] = useState<HealthResponse | null>(null);
  const [tailnetStatus, setTailnetStatus] = useState<TailnetStatusResponse | null>(null);
  const [peers, setPeers] = useState<TailnetPeer[]>([]);
  const [rooms, setRooms] = useState<Room[]>([]);
  const [auditLogs, setAuditLogs] = useState<AuditLogEntry[]>([]);
  const [wsState, setWsState] = useState<SignalingSocketState>('closed');
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const loadState = useCallback(async () => {
    setLoading(true);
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
        api.getAuditLogs(15),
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
          ? `Backend unreachable (${err.message}). Start tailassist-agent (--dev-local or TAILASSIST_MODE=tailnet).`
          : 'Backend unreachable.',
      );
    } finally {
      setLoading(false);
    }
  }, [guestLink]);

  useEffect(() => {
    void loadState();
    const timer = window.setInterval(() => {
      void loadState();
    }, 8000);
    return () => window.clearInterval(timer);
  }, [loadState]);

  // Keep a live auto-reconnecting signaling WebSocket open for the newest active room
  // so Host Approval Gate knocks & peer presence updates arrive in real time.
  const primaryRoomId = rooms[0]?.id ?? '';
  const primaryRoomToken = rooms[0]?.token ?? '';
  useEffect(() => {
    if (!primaryRoomId || !primaryRoomToken) {
      setWsState('closed');
      return;
    }
    const sock = new SignalingSocket({
      roomId: primaryRoomId,
      participantId: 'p_host',
      token: primaryRoomToken,
      onStateChange: setWsState,
      onMessage: (env) => {
        if (
          env.type === 'approval_update' ||
          env.type === 'peer_joined' ||
          env.type === 'peer_left'
        ) {
          void loadState();
        }
      },
    });
    sock.connect();
    return () => sock.close();
  }, [primaryRoomId, primaryRoomToken, loadState]);

  const pendingTotal = rooms.reduce((sum, room) => sum + room.pending_count, 0);

  return (
    <div className="min-h-screen bg-slate-950 text-slate-100">
      <header className="sticky top-0 z-20 border-b border-slate-800/80 bg-slate-950/90 backdrop-blur">
        <div className="mx-auto flex max-w-6xl flex-wrap items-center justify-between gap-4 px-4 py-3.5 sm:px-6">
          <div className="flex items-center gap-3">
            <div className="flex h-9 w-9 items-center justify-center rounded-xl bg-sky-500/15 ring-1 ring-sky-500/40">
              <Shield className="h-5 w-5 text-sky-400" />
            </div>
            <div>
              <div className="flex items-center gap-2">
                <h1 className="text-base font-bold tracking-tight text-white">TailAssist</h1>
                <span className="rounded-md border border-slate-700 bg-slate-900 px-1.5 py-0.5 font-mono text-[10px] text-slate-400">
                  PRIVATE DEV
                </span>
              </div>
              <p className="text-xs text-slate-400">
                Serverless Remote Desktop &amp; Meet over Embedded Tailscale + WebRTC
              </p>
            </div>
          </div>

          <div className="flex items-center gap-2.5 text-xs">
            <span
              className={`inline-flex items-center gap-1.5 rounded-full border px-3 py-1 font-medium ${
                health?.status !== 'ok'
                  ? 'border-rose-500/30 bg-rose-500/10 text-rose-300'
                  : tailnetStatus?.mode === 'tailnet' && !tailnetStatus.ready
                    ? 'border-amber-500/30 bg-amber-500/10 text-amber-300'
                    : 'border-emerald-500/30 bg-emerald-500/10 text-emerald-300'
              }`}
            >
              <span
                className={`h-2 w-2 rounded-full ${
                  health?.status !== 'ok'
                    ? 'bg-rose-400'
                    : tailnetStatus?.mode === 'tailnet' && !tailnetStatus.ready
                      ? 'bg-amber-400'
                      : 'bg-emerald-400'
                }`}
              />
              {health?.status !== 'ok'
                ? 'agent offline'
                : tailnetStatus?.mode === 'tailnet' && !tailnetStatus.ready
                  ? `tailnet ${tailnetStatus.backend_state}`
                  : `${health.mode} online`}
            </span>
          </div>
        </div>

        {!guestLink && (
          <nav className="mx-auto flex max-w-6xl gap-1 overflow-x-auto px-4 pb-2 sm:px-6">
            {NAV_TABS.map(({ key, label, icon: Icon }) => {
              const active = activeTab === key;
              return (
                <button
                  key={key}
                  type="button"
                  onClick={() => setActiveTab(key)}
                  className={`inline-flex shrink-0 items-center gap-2 rounded-xl px-3.5 py-2 text-xs font-medium transition ${
                    active
                      ? 'bg-sky-500/15 text-sky-200 ring-1 ring-sky-500/40'
                      : 'text-slate-400 hover:bg-slate-900 hover:text-slate-200'
                  }`}
                >
                  <Icon className="h-3.5 w-3.5" />
                  {label}
                  {key === 'host' && pendingTotal > 0 && (
                    <span className="rounded-full bg-amber-400 px-1.5 py-0.5 text-[10px] font-bold text-slate-950">
                      {pendingTotal}
                    </span>
                  )}
                </button>
              );
            })}
          </nav>
        )}
      </header>

      <main className="mx-auto max-w-6xl px-4 py-6 sm:px-6">
        {guestLink ? (
          <GuestJoinView
            roomId={guestLink.roomId}
            token={guestLink.token}
            onExitGuestMode={() => {
              window.history.replaceState({}, '', '/');
              setGuestLink(null);
            }}
          />
        ) : (
          <>
            {activeTab === 'host' && (
              <HostDashboard
                health={health}
                tailnetStatus={tailnetStatus}
                peers={peers}
                rooms={rooms}
                auditLogs={auditLogs}
                wsState={wsState}
                loading={loading}
                error={error}
                onRefresh={loadState}
                onRoomsChanged={loadState}
              />
            )}
            {activeTab === 'session' && (
              <RemoteSessionPanel rooms={rooms} onRoomsChanged={loadState} />
            )}
            {activeTab === 'meet' && (
              <MeetGridPanel rooms={rooms} onOpenRemoteDesktop={() => setActiveTab('session')} />
            )}
            {activeTab === 'chat' && <ChatPanel rooms={rooms} />}
            {activeTab === 'files' && <FilesPanel />}
            {activeTab === 'settings' && <SettingsPanel health={health} />}
          </>
        )}
      </main>
    </div>
  );
}

export default App;
