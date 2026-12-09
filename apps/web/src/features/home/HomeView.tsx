import type {
  HealthResponse,
  Room,
  TailnetPeer,
  TailnetStatusResponse,
} from '@tailassist/protocol';
import {
  ArrowRight,
  Check,
  Copy,
  ExternalLink,
  Laptop,
  LogIn,
  MonitorUp,
  Plus,
  ShieldCheck,
  Trash2,
} from 'lucide-react';
import { useState } from 'react';
import { api } from '../../lib/api';

interface HomeViewProps {
  health: HealthResponse | null;
  tailnetStatus: TailnetStatusResponse | null;
  peers: TailnetPeer[];
  rooms: Room[];
  error: string | null;
  onRefresh: () => Promise<void>;
  onOpenSession: (roomId: string, autoShare?: boolean) => void;
}

export function HomeView({
  health,
  tailnetStatus,
  peers,
  rooms,
  error,
  onRefresh,
  onOpenSession,
}: HomeViewProps) {
  const [starting, setStarting] = useState(false);
  const [busyId, setBusyId] = useState<string | null>(null);
  const [copiedId, setCopiedId] = useState<string | null>(null);
  const [localError, setLocalError] = useState<string | null>(null);

  const needsTailscaleLogin = tailnetStatus?.mode === 'tailnet' && !tailnetStatus.ready;
  const defaultMode = tailnetStatus?.funnel_active ? 'guest_funnel' : 'private_tailnet';

  const handleStartSession = async (autoShare: boolean) => {
    if (starting) return;
    setStarting(true);
    setLocalError(null);
    try {
      const hostLabel = tailnetStatus?.hostname ?? health?.hostname ?? 'TailAssist';
      const created = await api.createRoom({
        title: `${hostLabel} Screen Share`,
        mode: defaultMode,
      });
      await onRefresh();
      onOpenSession(created.room.id, autoShare);
    } catch (err) {
      setLocalError(err instanceof Error ? err.message : 'Unable to start session');
    } finally {
      setStarting(false);
    }
  };

  const handleEndRoom = async (roomId: string) => {
    setBusyId(roomId);
    setLocalError(null);
    try {
      await api.closeRoom(roomId);
      await onRefresh();
    } catch (err) {
      setLocalError(err instanceof Error ? err.message : 'Unable to end session');
    } finally {
      setBusyId(null);
    }
  };

  const handleCopy = async (key: string, text: string) => {
    try {
      await navigator.clipboard.writeText(text);
      setCopiedId(key);
      window.setTimeout(() => setCopiedId((curr) => (curr === key ? null : curr)), 1600);
    } catch {
      // Ignore clipboard write rejection
    }
  };

  const handleStartLogin = async () => {
    setLocalError(null);
    try {
      const resp = await api.startTailnetLogin();
      await onRefresh();
      if (resp.auth_url) {
        window.open(resp.auth_url, '_blank', 'noopener,noreferrer');
      }
    } catch (err) {
      setLocalError(err instanceof Error ? err.message : 'Unable to open Tailscale login');
    }
  };

  const onlinePeers = peers.filter((p) => p.online);
  const offlinePeers = peers.filter((p) => !p.online);

  return (
    <div className="mx-auto max-w-3xl space-y-6">
      {/* Zero-CLI Tailscale Sign-In Card (only shown when login is needed) */}
      {needsTailscaleLogin && (
        <section className="rounded-2xl border border-sky-500/40 bg-sky-500/10 p-5">
          <div className="flex flex-wrap items-center justify-between gap-4">
            <div className="space-y-1">
              <h2 className="text-base font-semibold text-white">Sign in with Tailscale</h2>
              <p className="text-xs text-sky-100/80">
                Connect this computer to your private Tailscale network once — no terminal needed.
              </p>
            </div>
            {tailnetStatus.auth_url ? (
              <a
                href={tailnetStatus.auth_url}
                target="_blank"
                rel="noreferrer"
                className="inline-flex items-center gap-2 rounded-xl bg-sky-400 px-4 py-2.5 text-sm font-semibold text-slate-950 transition hover:bg-sky-300"
              >
                <ExternalLink className="h-4 w-4" />
                Sign in to Tailscale
              </a>
            ) : (
              <button
                type="button"
                onClick={() => void handleStartLogin()}
                className="inline-flex items-center gap-2 rounded-xl bg-sky-400 px-4 py-2.5 text-sm font-semibold text-slate-950 transition hover:bg-sky-300"
              >
                <LogIn className="h-4 w-4" />
                Sign in to Tailscale
              </button>
            )}
          </div>
        </section>
      )}

      {(error || localError) && (
        <div className="rounded-xl border border-rose-500/30 bg-rose-500/10 px-4 py-3 text-sm text-rose-200">
          {localError ?? error}
        </div>
      )}

      {/* Primary Hero Card: 1-Click Share */}
      <section className="rounded-3xl border border-slate-800/90 bg-gradient-to-b from-slate-900/90 to-slate-900/50 p-7 sm:p-8">
        <div className="flex flex-col gap-6 sm:flex-row sm:items-center sm:justify-between">
          <div className="space-y-2">
            <h2 className="text-xl font-semibold tracking-tight text-white">Share this screen</h2>
            <p className="max-w-md text-sm text-slate-400">
              Start an encrypted session with a 6-digit PIN and approval popup. View-only by default
              — grant control only when you want.
            </p>
            {tailnetStatus?.ready && tailnetStatus.magic_dns_name && (
              <p className="inline-flex items-center gap-1.5 pt-1 text-xs text-emerald-300">
                <ShieldCheck className="h-3.5 w-3.5" />
                Reachable on your tailnet at{' '}
                <span className="font-mono text-emerald-200">{tailnetStatus.magic_dns_name}</span>
              </p>
            )}
          </div>

          <div className="flex shrink-0 flex-col gap-2.5">
            <button
              type="button"
              disabled={starting}
              onClick={() => void handleStartSession(true)}
              className="inline-flex items-center justify-center gap-2 rounded-2xl bg-sky-500 px-5 py-3 text-sm font-semibold text-slate-950 shadow-lg shadow-sky-500/15 transition hover:bg-sky-400 disabled:opacity-60"
            >
              <MonitorUp className="h-4 w-4" />
              {starting ? 'Starting...' : 'Share Screen & Start'}
            </button>
            <button
              type="button"
              disabled={starting}
              onClick={() => void handleStartSession(false)}
              className="inline-flex items-center justify-center gap-1.5 rounded-xl border border-slate-800 bg-slate-950/60 px-4 py-2 text-xs font-medium text-slate-300 transition hover:border-slate-700 hover:text-white disabled:opacity-60"
            >
              <Plus className="h-3.5 w-3.5" />
              Start Chat / Files Session
            </button>
          </div>
        </div>
      </section>

      {/* Active Sessions (only rendered when at least one session exists) */}
      {rooms.length > 0 && (
        <section className="space-y-3">
          <h3 className="px-1 text-xs font-semibold uppercase tracking-wider text-slate-400">
            Active Sessions
          </h3>
          {rooms.map((room) => {
            const shareUrl = api.shareURL(room, tailnetStatus);
            const guestCount = room.participants.filter(
              (p) => p.role !== 'host' && p.approval_state === 'approved',
            ).length;
            return (
              <div
                key={room.id}
                className="flex flex-wrap items-center justify-between gap-4 rounded-2xl border border-slate-800 bg-slate-900/70 p-4"
              >
                <div className="min-w-0 space-y-1">
                  <div className="flex flex-wrap items-center gap-2">
                    <p className="text-sm font-semibold text-white">{room.title}</p>
                    {room.pending_count > 0 && (
                      <span className="rounded-full bg-amber-400 px-2 py-0.5 text-[11px] font-bold text-slate-950">
                        {room.pending_count} waiting
                      </span>
                    )}
                  </div>
                  <div className="flex flex-wrap items-center gap-3 text-xs text-slate-400">
                    <span>
                      PIN:{' '}
                      <span className="font-mono font-semibold tracking-widest text-amber-300">
                        {room.pin}
                      </span>
                    </span>
                    <span>·</span>
                    <span>
                      {guestCount === 0
                        ? 'No viewers yet'
                        : `${guestCount} viewer${guestCount === 1 ? '' : 's'}`}
                    </span>
                    <button
                      type="button"
                      onClick={() => void handleCopy(room.id, shareUrl)}
                      className="inline-flex items-center gap-1 text-sky-300 hover:text-sky-200"
                    >
                      {copiedId === room.id ? (
                        <Check className="h-3 w-3 text-emerald-400" />
                      ) : (
                        <Copy className="h-3 w-3" />
                      )}
                      {copiedId === room.id ? 'Copied link' : 'Copy link'}
                    </button>
                  </div>
                </div>

                <div className="flex items-center gap-2">
                  <button
                    type="button"
                    onClick={() => onOpenSession(room.id, false)}
                    className="inline-flex items-center gap-1.5 rounded-xl bg-sky-500/15 px-3.5 py-2 text-xs font-semibold text-sky-200 ring-1 ring-sky-500/40 transition hover:bg-sky-500/25"
                  >
                    Open
                    <ArrowRight className="h-3.5 w-3.5" />
                  </button>
                  <button
                    type="button"
                    disabled={busyId === room.id}
                    onClick={() => void handleEndRoom(room.id)}
                    aria-label="End session"
                    className="inline-flex items-center rounded-xl border border-slate-800 bg-slate-950 p-2 text-slate-400 transition hover:border-rose-500/40 hover:text-rose-300 disabled:opacity-50"
                  >
                    <Trash2 className="h-3.5 w-3.5" />
                  </button>
                </div>
              </div>
            );
          })}
        </section>
      )}

      {/* Your Tailscale Devices */}
      <section className="rounded-2xl border border-slate-800/80 bg-slate-900/60 p-5">
        <div className="flex items-center justify-between gap-2">
          <div>
            <h3 className="text-sm font-semibold text-white">Your Tailscale Devices</h3>
            <p className="text-xs text-slate-400">
              {onlinePeers.length} online · {peers.length} total
            </p>
          </div>
        </div>

        {peers.length === 0 ? (
          <p className="mt-4 rounded-xl border border-dashed border-slate-800 p-5 text-center text-xs text-slate-500">
            {tailnetStatus?.mode === 'dev-local'
              ? 'Running in local preview mode. Start with --dev-local=false to discover your Tailscale devices.'
              : 'No other devices found on this tailnet yet.'}
          </p>
        ) : (
          <div className="mt-4 divide-y divide-slate-800/80 overflow-hidden rounded-xl border border-slate-800/80 bg-slate-950/50">
            {[...onlinePeers, ...offlinePeers].map((peer) => (
              <div
                key={peer.id}
                className="flex items-center justify-between gap-3 px-4 py-3 text-sm"
              >
                <div className="flex min-w-0 items-center gap-3">
                  <span
                    className={`h-2 w-2 shrink-0 rounded-full ${
                      peer.online ? 'bg-emerald-400' : 'bg-slate-600'
                    }`}
                  />
                  <Laptop className="h-4 w-4 shrink-0 text-slate-400" />
                  <div className="min-w-0">
                    <p className="truncate font-medium text-slate-100">{peer.hostname}</p>
                    <p className="truncate font-mono text-[11px] text-slate-500">
                      {peer.os || 'device'}
                      {peer.tailnet_ips?.[0] ? ` · ${peer.tailnet_ips[0]}` : ''}
                    </p>
                  </div>
                </div>

                {peer.online && peer.dns_name ? (
                  <a
                    href={`https://${peer.dns_name}`}
                    target="_blank"
                    rel="noreferrer"
                    className="inline-flex shrink-0 items-center gap-1 rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-xs font-medium text-slate-200 transition hover:border-sky-500/50 hover:text-white"
                  >
                    Open
                    <ExternalLink className="h-3 w-3" />
                  </a>
                ) : (
                  <span className="text-xs text-slate-600">Offline</span>
                )}
              </div>
            ))}
          </div>
        )}
      </section>
    </div>
  );
}
