import type { HealthResponse, Room, RoomMode } from '@tailassist/protocol';
import {
  Check,
  Copy,
  Globe,
  KeyRound,
  Lock,
  Plus,
  RefreshCw,
  ShieldAlert,
  ShieldCheck,
  Trash2,
  UserCheck,
  UserPlus,
  UserX,
} from 'lucide-react';
import { useState } from 'react';
import { api } from '../../lib/api';

interface HostDashboardProps {
  health: HealthResponse | null;
  rooms: Room[];
  loading: boolean;
  error: string | null;
  onRefresh: () => Promise<void>;
  onRoomsChanged: () => Promise<void>;
}

export function HostDashboard({
  health,
  rooms,
  loading,
  error,
  onRefresh,
  onRoomsChanged,
}: HostDashboardProps) {
  const [title, setTitle] = useState('Remote Support Session');
  const [mode, setMode] = useState<RoomMode>('guest_funnel');
  const [creating, setCreating] = useState(false);
  const [busyId, setBusyId] = useState<string | null>(null);
  const [copiedKey, setCopiedKey] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);

  const handleCreateRoom = async (e: React.FormEvent) => {
    e.preventDefault();
    setCreating(true);
    setActionError(null);
    try {
      await api.createRoom({ title: title.trim() || undefined, mode });
      await onRoomsChanged();
    } catch (err) {
      setActionError(err instanceof Error ? err.message : 'Failed to create room');
    } finally {
      setCreating(false);
    }
  };

  const handleCopy = async (key: string, value: string) => {
    try {
      await navigator.clipboard.writeText(value);
      setCopiedKey(key);
      window.setTimeout(() => setCopiedKey((curr) => (curr === key ? null : curr)), 1800);
    } catch {
      setActionError('Clipboard write blocked by browser permissions');
    }
  };

  const handleSimulateGuestJoin = async (room: Room) => {
    if (!room.token || !room.pin) return;
    setBusyId(room.id);
    setActionError(null);
    try {
      const guestIndex = room.participants.length;
      await api.requestJoin(room.id, {
        token: room.token,
        pin: room.pin,
        display_name: `Browser Guest #${guestIndex}`,
        role: 'guest',
      });
      await onRoomsChanged();
    } catch (err) {
      setActionError(err instanceof Error ? err.message : 'Join simulation failed');
    } finally {
      setBusyId(null);
    }
  };

  const handleApprove = async (roomId: string, participantId: string, grantInput: boolean) => {
    setBusyId(participantId);
    setActionError(null);
    try {
      await api.approveParticipant(roomId, {
        participant_id: participantId,
        grant_input: grantInput,
      });
      await onRoomsChanged();
    } catch (err) {
      setActionError(err instanceof Error ? err.message : 'Approval failed');
    } finally {
      setBusyId(null);
    }
  };

  const handleRevoke = async (roomId: string, participantId: string) => {
    setBusyId(participantId);
    setActionError(null);
    try {
      await api.revokeParticipant(roomId, {
        participant_id: participantId,
        reason: 'Revoked by host',
      });
      await onRoomsChanged();
    } catch (err) {
      setActionError(err instanceof Error ? err.message : 'Revoke failed');
    } finally {
      setBusyId(null);
    }
  };

  const handleCloseRoom = async (roomId: string) => {
    setBusyId(roomId);
    setActionError(null);
    try {
      await api.closeRoom(roomId);
      await onRoomsChanged();
    } catch (err) {
      setActionError(err instanceof Error ? err.message : 'Failed to close room');
    } finally {
      setBusyId(null);
    }
  };

  const pendingApprovals = rooms.flatMap((room) =>
    room.participants
      .filter((p) => p.approval_state === 'pending_approval')
      .map((participant) => ({ room, participant })),
  );

  return (
    <div className="space-y-6">
      {/* Top Status & Room Generator Grid */}
      <div className="grid gap-6 lg:grid-cols-12">
        {/* Tailnet Node Status Card */}
        <section className="rounded-2xl border border-slate-800/80 bg-slate-900/70 p-6 lg:col-span-5">
          <div className="flex items-start justify-between gap-4">
            <div>
              <p className="text-xs font-semibold uppercase tracking-wider text-sky-400">
                Embedded Transport
              </p>
              <h2 className="mt-1 text-lg font-semibold text-white">Host Node Status</h2>
            </div>
            <button
              type="button"
              onClick={() => void onRefresh()}
              disabled={loading}
              className="inline-flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-800/80 px-2.5 py-1.5 text-xs font-medium text-slate-200 transition hover:border-slate-600 hover:bg-slate-800 disabled:opacity-50"
            >
              <RefreshCw className={`h-3.5 w-3.5 ${loading ? 'animate-spin' : ''}`} />
              Refresh
            </button>
          </div>

          <dl className="mt-5 grid grid-cols-2 gap-3 text-sm">
            <div className="rounded-xl border border-slate-800 bg-slate-950/60 p-3">
              <dt className="text-xs text-slate-400">Hostname</dt>
              <dd className="mt-1 font-mono text-sm text-slate-100">
                {health?.hostname ?? 'Connecting...'}
              </dd>
            </div>
            <div className="rounded-xl border border-slate-800 bg-slate-950/60 p-3">
              <dt className="text-xs text-slate-400">Runtime Mode</dt>
              <dd className="mt-1 font-mono text-sm text-sky-300">{health?.mode ?? '—'}</dd>
            </div>
            <div className="rounded-xl border border-slate-800 bg-slate-950/60 p-3">
              <dt className="text-xs text-slate-400">Guest Funnel</dt>
              <dd className="mt-1 text-sm font-medium text-slate-200">
                {health?.funnel_active ? 'Active (ListenFunnel)' : 'Standby (On-Demand)'}
              </dd>
            </div>
            <div className="rounded-xl border border-slate-800 bg-slate-950/60 p-3">
              <dt className="text-xs text-slate-400">UI Bundle</dt>
              <dd className="mt-1 text-sm font-medium text-slate-200">
                {health?.embedded_ui ? 'Embedded (-tags embedui)' : 'External Vite HMR'}
              </dd>
            </div>
          </dl>

          <div className="mt-4 flex items-center justify-between rounded-xl border border-emerald-500/20 bg-emerald-500/5 px-3.5 py-2.5 text-xs text-emerald-300">
            <span className="inline-flex items-center gap-2">
              <ShieldCheck className="h-4 w-4 text-emerald-400" />
              Zero-trust input guard active (view-only by default)
            </span>
            <span className="font-mono text-emerald-400/90">v{health?.version ?? '0.1.0'}</span>
          </div>
        </section>

        {/* Create Room & PIN Generator */}
        <section className="rounded-2xl border border-slate-800/80 bg-slate-900/70 p-6 lg:col-span-7">
          <div>
            <p className="text-xs font-semibold uppercase tracking-wider text-sky-400">
              Zero-CLI Session Launcher
            </p>
            <h2 className="mt-1 text-lg font-semibold text-white">
              Create Room Link &amp; 6-Digit PIN
            </h2>
          </div>

          <form onSubmit={handleCreateRoom} className="mt-5 space-y-4">
            <div>
              <label htmlFor="room-title" className="block text-xs font-medium text-slate-300">
                Session Title
              </label>
              <input
                id="room-title"
                type="text"
                value={title}
                onChange={(e) => setTitle(e.target.value)}
                placeholder="e.g. Architecture Pair Review"
                className="mt-1.5 w-full rounded-xl border border-slate-700 bg-slate-950 px-3.5 py-2.5 text-sm text-slate-100 placeholder:text-slate-500 focus:border-sky-500 focus:outline-none focus:ring-2 focus:ring-sky-500/20"
              />
            </div>

            <div className="grid gap-3 sm:grid-cols-2">
              <button
                type="button"
                onClick={() => setMode('guest_funnel')}
                className={`flex items-start gap-3 rounded-xl border p-3.5 text-left transition ${
                  mode === 'guest_funnel'
                    ? 'border-sky-500 bg-sky-500/10 text-white'
                    : 'border-slate-800 bg-slate-950/60 text-slate-300 hover:border-slate-700'
                }`}
              >
                <Globe className="mt-0.5 h-4 w-4 shrink-0 text-sky-400" />
                <div>
                  <p className="text-sm font-medium">Guest Browser Meet / Support</p>
                  <p className="mt-0.5 text-xs text-slate-400">
                    Token + 6-digit PIN + Host Approval Gate over on-demand Funnel
                  </p>
                </div>
              </button>

              <button
                type="button"
                onClick={() => setMode('private_tailnet')}
                className={`flex items-start gap-3 rounded-xl border p-3.5 text-left transition ${
                  mode === 'private_tailnet'
                    ? 'border-sky-500 bg-sky-500/10 text-white'
                    : 'border-slate-800 bg-slate-950/60 text-slate-300 hover:border-slate-700'
                }`}
              >
                <Lock className="mt-0.5 h-4 w-4 shrink-0 text-emerald-400" />
                <div>
                  <p className="text-sm font-medium">Private Tailnet</p>
                  <p className="mt-0.5 text-xs text-slate-400">
                    Embedded tsnet ListenTLS with WhoIs identity verification
                  </p>
                </div>
              </button>
            </div>

            <div className="flex flex-wrap items-center justify-between gap-3 pt-1">
              <p className="text-xs text-slate-400">
                Rooms expire automatically and never expose control until explicitly granted.
              </p>
              <button
                type="submit"
                disabled={creating}
                className="inline-flex items-center gap-2 rounded-xl bg-sky-500 px-4 py-2.5 text-sm font-semibold text-slate-950 transition hover:bg-sky-400 disabled:opacity-60"
              >
                <Plus className="h-4 w-4" />
                {creating ? 'Creating...' : 'Generate Room & PIN'}
              </button>
            </div>
          </form>
        </section>
      </div>

      {(error || actionError) && (
        <div className="flex items-center gap-2.5 rounded-xl border border-rose-500/30 bg-rose-500/10 px-4 py-3 text-sm text-rose-200">
          <ShieldAlert className="h-4 w-4 shrink-0 text-rose-400" />
          <span>{actionError ?? error}</span>
        </div>
      )}

      {/* Host Approval Gate Queue */}
      {pendingApprovals.length > 0 && (
        <section className="rounded-2xl border border-amber-500/40 bg-amber-500/10 p-5">
          <div className="flex items-center gap-2.5">
            <ShieldAlert className="h-5 w-5 text-amber-400" />
            <h3 className="text-base font-semibold text-amber-100">
              Host Approval Gate ({pendingApprovals.length} waiting)
            </h3>
          </div>
          <p className="mt-1 text-xs text-amber-200/80">
            Guests verified the room token and 6-digit PIN and are waiting for your explicit
            approval before WebRTC media or data channels connect.
          </p>

          <div className="mt-4 space-y-2.5">
            {pendingApprovals.map(({ room, participant }) => (
              <div
                key={participant.id}
                className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-amber-500/30 bg-slate-950/80 px-4 py-3"
              >
                <div>
                  <p className="text-sm font-medium text-white">
                    {participant.display_name}{' '}
                    <span className="ml-1.5 rounded-md bg-slate-800 px-2 py-0.5 font-mono text-[11px] text-slate-300">
                      {participant.role}
                    </span>
                  </p>
                  <p className="mt-0.5 text-xs text-slate-400">
                    Room: <span className="text-slate-200">{room.title}</span> (
                    <span className="font-mono">{room.id}</span>)
                  </p>
                </div>

                <div className="flex flex-wrap items-center gap-2">
                  <button
                    type="button"
                    disabled={busyId === participant.id}
                    onClick={() => void handleApprove(room.id, participant.id, false)}
                    className="inline-flex items-center gap-1.5 rounded-lg bg-emerald-500 px-3 py-1.5 text-xs font-semibold text-slate-950 transition hover:bg-emerald-400 disabled:opacity-50"
                  >
                    <UserCheck className="h-3.5 w-3.5" />
                    Approve (View-Only)
                  </button>
                  <button
                    type="button"
                    disabled={busyId === participant.id}
                    onClick={() => void handleApprove(room.id, participant.id, true)}
                    className="inline-flex items-center gap-1.5 rounded-lg border border-sky-500/40 bg-sky-500/15 px-3 py-1.5 text-xs font-semibold text-sky-200 transition hover:bg-sky-500/25 disabled:opacity-50"
                  >
                    <KeyRound className="h-3.5 w-3.5" />
                    Approve + Input
                  </button>
                  <button
                    type="button"
                    disabled={busyId === participant.id}
                    onClick={() => void handleRevoke(room.id, participant.id)}
                    className="inline-flex items-center gap-1.5 rounded-lg border border-rose-500/40 bg-rose-500/15 px-3 py-1.5 text-xs font-semibold text-rose-200 transition hover:bg-rose-500/25 disabled:opacity-50"
                  >
                    <UserX className="h-3.5 w-3.5" />
                    Deny
                  </button>
                </div>
              </div>
            ))}
          </div>
        </section>
      )}

      {/* Active Rooms List */}
      <section className="rounded-2xl border border-slate-800/80 bg-slate-900/70 p-6">
        <div className="flex items-center justify-between gap-4">
          <div>
            <h3 className="text-base font-semibold text-white">Active Rooms ({rooms.length})</h3>
            <p className="mt-0.5 text-xs text-slate-400">
              Live signaling rooms hosted by this TailAssist instance.
            </p>
          </div>
        </div>

        {rooms.length === 0 ? (
          <div className="mt-5 rounded-xl border border-dashed border-slate-800 bg-slate-950/50 p-8 text-center">
            <p className="text-sm font-medium text-slate-300">No active rooms yet</p>
            <p className="mt-1 text-xs text-slate-500">
              Generate a room above to create a 128-bit room token and 6-digit PIN, then test the
              Host Approval Gate.
            </p>
          </div>
        ) : (
          <div className="mt-5 space-y-4">
            {rooms.map((room) => {
              const shareUrl = api.shareURL(room);
              return (
                <div
                  key={room.id}
                  className="rounded-xl border border-slate-800 bg-slate-950/70 p-4"
                >
                  <div className="flex flex-wrap items-start justify-between gap-3">
                    <div>
                      <div className="flex flex-wrap items-center gap-2">
                        <h4 className="text-sm font-semibold text-white">{room.title}</h4>
                        <span className="rounded-md bg-slate-800 px-2 py-0.5 font-mono text-[11px] text-slate-300">
                          {room.id}
                        </span>
                        <span className="rounded-md border border-sky-500/30 bg-sky-500/10 px-2 py-0.5 text-[11px] font-medium text-sky-300">
                          {room.mode === 'private_tailnet' ? 'Private Tailnet' : 'Guest Funnel'}
                        </span>
                      </div>

                      <div className="mt-2.5 flex flex-wrap items-center gap-3 text-xs">
                        <div className="inline-flex items-center gap-2 rounded-lg border border-slate-800 bg-slate-900 px-2.5 py-1.5">
                          <span className="text-slate-400">PIN</span>
                          <span className="font-mono text-sm font-bold tracking-widest text-amber-300">
                            {room.pin ?? '------'}
                          </span>
                          {room.pin && (
                            <button
                              type="button"
                              onClick={() => void handleCopy(`pin-${room.id}`, room.pin ?? '')}
                              className="text-slate-400 hover:text-white"
                              aria-label="Copy PIN"
                            >
                              {copiedKey === `pin-${room.id}` ? (
                                <Check className="h-3.5 w-3.5 text-emerald-400" />
                              ) : (
                                <Copy className="h-3.5 w-3.5" />
                              )}
                            </button>
                          )}
                        </div>

                        <button
                          type="button"
                          onClick={() => void handleCopy(`url-${room.id}`, shareUrl)}
                          className="inline-flex items-center gap-1.5 rounded-lg border border-slate-800 bg-slate-900 px-2.5 py-1.5 text-slate-300 transition hover:border-slate-700 hover:text-white"
                        >
                          {copiedKey === `url-${room.id}` ? (
                            <Check className="h-3.5 w-3.5 text-emerald-400" />
                          ) : (
                            <Copy className="h-3.5 w-3.5" />
                          )}
                          Copy Share Link
                        </button>
                      </div>
                    </div>

                    <div className="flex flex-wrap items-center gap-2">
                      <button
                        type="button"
                        disabled={busyId === room.id}
                        onClick={() => void handleSimulateGuestJoin(room)}
                        className="inline-flex items-center gap-1.5 rounded-lg border border-sky-500/40 bg-sky-500/10 px-3 py-1.5 text-xs font-medium text-sky-200 transition hover:bg-sky-500/20 disabled:opacity-50"
                      >
                        <UserPlus className="h-3.5 w-3.5" />
                        Simulate Guest Join
                      </button>
                      <button
                        type="button"
                        disabled={busyId === room.id}
                        onClick={() => void handleCloseRoom(room.id)}
                        className="inline-flex items-center gap-1.5 rounded-lg border border-rose-500/30 bg-rose-500/10 px-3 py-1.5 text-xs font-medium text-rose-300 transition hover:bg-rose-500/20 disabled:opacity-50"
                      >
                        <Trash2 className="h-3.5 w-3.5" />
                        End Room
                      </button>
                    </div>
                  </div>

                  {/* Participants */}
                  <div className="mt-4 border-t border-slate-800/80 pt-3">
                    <p className="text-[11px] font-medium uppercase tracking-wider text-slate-500">
                      Participants ({room.participants.length})
                    </p>
                    <div className="mt-2 flex flex-wrap gap-2">
                      {room.participants.map((p) => (
                        <div
                          key={p.id}
                          className="inline-flex items-center gap-2 rounded-lg border border-slate-800 bg-slate-900/90 px-2.5 py-1.5 text-xs"
                        >
                          <span
                            className={`h-2 w-2 rounded-full ${
                              p.approval_state === 'approved'
                                ? 'bg-emerald-400'
                                : p.approval_state === 'pending_approval'
                                  ? 'bg-amber-400'
                                  : 'bg-rose-500'
                            }`}
                          />
                          <span className="font-medium text-slate-200">{p.display_name}</span>
                          <span className="text-[11px] text-slate-400">
                            {p.input_granted ? 'control' : 'view-only'}
                          </span>
                          {p.role !== 'host' && p.approval_state === 'approved' && (
                            <button
                              type="button"
                              onClick={() => void handleRevoke(room.id, p.id)}
                              className="ml-1 text-[11px] text-rose-400 hover:text-rose-300"
                            >
                              Revoke
                            </button>
                          )}
                        </div>
                      ))}
                    </div>
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </section>
    </div>
  );
}
