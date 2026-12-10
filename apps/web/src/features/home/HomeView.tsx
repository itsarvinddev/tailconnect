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
  Globe,
  Laptop,
  Link2,
  LogIn,
  Monitor,
  MonitorUp,
  Search,
  Server,
  Smartphone,
  Trash2,
} from 'lucide-react';
import { useMemo, useState } from 'react';
import { api } from '../../lib/api';

interface HomeViewProps {
  health: HealthResponse | null;
  tailnetStatus: TailnetStatusResponse | null;
  peers: TailnetPeer[];
  rooms: Room[];
  error: string | null;
  onRefresh: () => Promise<void>;
  onOpenSession: (roomId: string, autoShare?: boolean) => void;
  onOpenJoinModal: () => void;
  onStartBrowserP2P: () => void;
  onConnectPeer: (peer: TailnetPeer) => Promise<void>;
}

function formatPin(pin?: string): string {
  if (!pin) return '—';
  const digits = pin.replace(/\D/g, '');
  if (digits.length === 6) return `${digits.slice(0, 3)}-${digits.slice(3)}`;
  return pin;
}

function PeerOsIcon({ os }: { os?: string }) {
  const norm = (os ?? '').toLowerCase();
  if (norm.includes('ios') || norm.includes('android')) {
    return <Smartphone className="h-3.5 w-3.5" />;
  }
  if (norm.includes('mac') || norm.includes('darwin')) {
    return <Laptop className="h-3.5 w-3.5" />;
  }
  if (norm.includes('linux')) {
    return <Server className="h-3.5 w-3.5" />;
  }
  return <Monitor className="h-3.5 w-3.5" />;
}

export function HomeView({
  health,
  tailnetStatus,
  peers,
  rooms,
  error,
  onRefresh,
  onOpenSession,
  onOpenJoinModal,
  onStartBrowserP2P,
  onConnectPeer,
}: HomeViewProps) {
  const [starting, setStarting] = useState(false);
  const [busyId, setBusyId] = useState<string | null>(null);
  const [connectingPeerId, setConnectingPeerId] = useState<string | null>(null);
  const [copiedId, setCopiedId] = useState<string | null>(null);
  const [localError, setLocalError] = useState<string | null>(null);
  const [searchQuery, setSearchQuery] = useState('');

  const agentReady = health?.status === 'ok';
  const needsTailscaleLogin = tailnetStatus?.mode === 'tailnet' && !tailnetStatus.ready;
  const defaultMode = tailnetStatus?.funnel_active ? 'guest_funnel' : 'private_tailnet';
  const hostName = tailnetStatus?.hostname ?? health?.hostname ?? '';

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

  const onlinePeers = useMemo(() => peers.filter((p) => p.online), [peers]);
  const orderedPeers = useMemo(() => {
    const q = searchQuery.trim().toLowerCase();
    const list = [...peers.filter((p) => p.online), ...peers.filter((p) => !p.online)];
    if (!q) return list;
    return list.filter((p) => {
      const hay =
        `${p.hostname} ${p.os ?? ''} ${p.dns_name ?? ''} ${(p.tailnet_ips ?? []).join(' ')}`.toLowerCase();
      return hay.includes(q);
    });
  }, [peers, searchQuery]);

  return (
    <div className="flex flex-1 flex-col">
      {/* Top Workbench Action Header */}
      <header className="flex flex-wrap items-center justify-between gap-4 border-b border-line px-6 py-4">
        <div className="min-w-0">
          <h1 className="text-[18px] font-semibold tracking-tight text-ink">Devices</h1>
          <p className="mt-0.5 text-[12.5px] text-ink-2">
            Direct WireGuard sessions across your tailnet, or share a browser PIN with host
            approval.
          </p>
        </div>

        <div className="flex shrink-0 flex-wrap items-center gap-2">
          <button
            type="button"
            onClick={onOpenJoinModal}
            className="ta-control-shadow inline-flex h-8 items-center justify-center gap-1.5 rounded-md border border-line-strong bg-surface px-3 text-xs font-medium text-ink transition hover:bg-surface-hover"
          >
            <Link2 className="h-3.5 w-3.5 text-ink-3" />
            Join Session
          </button>
          <button
            type="button"
            onClick={onStartBrowserP2P}
            className="ta-control-shadow inline-flex h-8 items-center justify-center gap-1.5 rounded-md border border-line-strong bg-surface px-3 text-xs font-medium text-ink transition hover:bg-surface-hover"
          >
            <Globe className="h-3.5 w-3.5 text-ink-3" />
            Browser P2P
          </button>
          {agentReady && (
            <>
              <button
                type="button"
                disabled={starting}
                onClick={() => void handleStartSession(false)}
                className="ta-control-shadow inline-flex h-8 items-center justify-center rounded-md border border-line-strong bg-surface px-3 text-xs font-medium text-ink transition hover:bg-surface-hover disabled:opacity-50"
              >
                Chat &amp; Files
              </button>
              <button
                type="button"
                disabled={starting}
                onClick={() => void handleStartSession(true)}
                className="ta-primary-shadow inline-flex h-8 items-center justify-center gap-1.5 rounded-md bg-accent px-3.5 text-xs font-medium text-accent-ink transition hover:bg-accent-hover disabled:opacity-50"
              >
                <MonitorUp className="h-3.5 w-3.5" />
                {starting ? 'Starting...' : 'Share Screen'}
              </button>
            </>
          )}
        </div>
      </header>

      {/* Zero-CLI Tailscale Sign-In Row (shown only when needed) */}
      {needsTailscaleLogin && (
        <section className="flex flex-wrap items-center justify-between gap-3 border-b border-line bg-accent-soft px-6 py-3">
          <div className="space-y-0.5">
            <h2 className="text-xs font-semibold text-ink">Sign in with Tailscale</h2>
            <p className="text-xs text-ink-2">
              Connect this computer to your private tailnet once — no terminal needed.
            </p>
          </div>
          {tailnetStatus.auth_url ? (
            <a
              href={tailnetStatus.auth_url}
              target="_blank"
              rel="noreferrer"
              className="ta-primary-shadow inline-flex h-7 items-center gap-1.5 rounded-md bg-accent px-3 text-xs font-medium text-accent-ink transition hover:bg-accent-hover"
            >
              <ExternalLink className="h-3.5 w-3.5" />
              Sign in to Tailscale
            </a>
          ) : (
            <button
              type="button"
              onClick={() => void handleStartLogin()}
              className="ta-primary-shadow inline-flex h-7 items-center gap-1.5 rounded-md bg-accent px-3 text-xs font-medium text-accent-ink transition hover:bg-accent-hover"
            >
              <LogIn className="h-3.5 w-3.5" />
              Sign in to Tailscale
            </button>
          )}
        </section>
      )}

      {!agentReady && error ? (
        <section className="flex flex-wrap items-center justify-between gap-3 border-b border-line bg-accent-soft px-6 py-3">
          <div className="space-y-0.5">
            <h2 className="text-xs font-semibold text-ink">Standalone Browser Mode</h2>
            <p className="text-xs text-ink-2">
              No local Desktop App detected — start a zero-install Browser-to-Browser P2P session or
              join any invite link right now. Install the Desktop App when you need OS-wide remote
              mouse &amp; keyboard control.
            </p>
          </div>
          <div className="flex items-center gap-2">
            <button
              type="button"
              onClick={onStartBrowserP2P}
              className="ta-primary-shadow inline-flex h-7 items-center gap-1.5 rounded-md bg-accent px-3 text-xs font-medium text-accent-ink transition hover:bg-accent-hover"
            >
              <Globe className="h-3.5 w-3.5" />
              Start Browser P2P
            </button>
            <button
              type="button"
              onClick={onOpenJoinModal}
              className="inline-flex h-7 items-center gap-1.5 rounded-md border border-line-strong bg-surface px-3 text-xs font-medium text-ink transition hover:bg-surface-hover"
            >
              Join Invite
            </button>
          </div>
        </section>
      ) : (
        (error || localError) && (
          <div className="border-b border-line bg-danger-soft px-6 py-2.5 text-xs text-danger-text">
            {localError ?? error}
          </div>
        )
      )}

      {/* Active Session Strips (tonal hairline rows — no competing bright primary CTA) */}
      {rooms.length > 0 && (
        <section aria-label="Active Sessions" className="divide-y divide-line border-b border-line">
          {rooms.map((room) => {
            const shareUrl = api.shareURL(room, tailnetStatus);
            const guestCount = room.participants.filter(
              (p) => p.role !== 'host' && p.approval_state === 'approved',
            ).length;
            const copied = copiedId === room.id;
            return (
              <div
                key={room.id}
                className="flex flex-wrap items-center justify-between gap-3 bg-accent-soft px-6 py-2.5"
              >
                <div className="flex min-w-0 flex-wrap items-center gap-x-2.5 gap-y-1">
                  <span className="inline-flex items-center gap-1.5 text-xs font-semibold text-accent-text">
                    <span className="h-1.5 w-1.5 rounded-full bg-live" />
                    Live
                  </span>
                  <span className="truncate text-[13px] font-medium text-ink">{room.title}</span>
                  <span className="whitespace-nowrap text-xs text-ink-2">
                    ·{' '}
                    {guestCount === 0
                      ? 'No viewers yet'
                      : `${guestCount} viewer${guestCount === 1 ? '' : 's'}`}
                  </span>
                  {room.pending_count > 0 && (
                    <span className="rounded-full bg-warn-soft px-2 py-0.5 font-mono text-[10.5px] font-semibold text-warn-text">
                      {room.pending_count} waiting
                    </span>
                  )}
                </div>

                <div className="flex shrink-0 items-center gap-2">
                  <button
                    type="button"
                    onClick={() => void handleCopy(room.id, shareUrl)}
                    title="Copy invite link"
                    className="inline-flex h-7 items-center gap-1.5 whitespace-nowrap rounded-md border border-line-strong bg-canvas px-2.5 font-mono text-[11.5px] font-semibold tracking-wide text-ink transition hover:border-accent hover:bg-surface"
                  >
                    <span>{copied ? 'Copied Link' : `PIN ${formatPin(room.pin)}`}</span>
                    {copied ? (
                      <Check className="h-3 w-3 text-live-text" />
                    ) : (
                      <Copy className="h-3 w-3 text-ink-3" />
                    )}
                  </button>

                  <button
                    type="button"
                    onClick={() => onOpenSession(room.id, false)}
                    className="ta-control-shadow inline-flex h-7 items-center gap-1 rounded-md border border-line-strong bg-surface px-2.5 text-xs font-medium text-ink transition hover:bg-surface-hover"
                  >
                    Open Studio
                    <ArrowRight className="h-3 w-3" />
                  </button>

                  <button
                    type="button"
                    disabled={busyId === room.id}
                    onClick={() => void handleEndRoom(room.id)}
                    aria-label="End session"
                    title="End session"
                    className="inline-flex h-7 w-7 items-center justify-center rounded-md text-ink-3 transition hover:bg-danger-soft hover:text-danger-text disabled:opacity-50"
                  >
                    <Trash2 className="h-3.5 w-3.5" />
                  </button>
                </div>
              </div>
            );
          })}
        </section>
      )}

      {/* Tailnet Machines Hairline Table */}
      <section className="flex flex-1 flex-col">
        <div className="flex flex-wrap items-center justify-between gap-3 px-6 pt-4 pb-2.5">
          <div className="flex items-baseline gap-2">
            <h2 className="text-[13px] font-semibold text-ink">Tailnet Machines</h2>
            <span className="font-mono text-[11.5px] text-ink-3">
              {onlinePeers.length} online / {peers.length}
            </span>
          </div>

          {peers.length > 0 && (
            <div className="relative w-full max-w-[230px]">
              <Search
                className="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2 text-ink-3"
                aria-hidden="true"
              />
              <input
                type="text"
                value={searchQuery}
                onChange={(e) => setSearchQuery(e.target.value)}
                placeholder="Filter hostname or IP..."
                aria-label="Filter devices"
                className="h-7 w-full rounded-md border border-line-strong bg-inset pr-2.5 pl-8 text-xs text-ink placeholder:text-ink-3 focus:border-accent focus:outline-none"
              />
            </div>
          )}
        </div>

        {peers.length === 0 ? (
          <div className="mx-6 my-4 rounded-lg border border-dashed border-line-strong bg-rail px-6 py-10 text-center">
            <p className="text-[13px] font-medium text-ink">
              {tailnetStatus?.mode === 'dev-local'
                ? 'Running in local preview mode'
                : 'No other devices found on this tailnet'}
            </p>
            <p className="mt-1 text-xs text-ink-2">
              {tailnetStatus?.mode === 'dev-local'
                ? 'Start TailAssist with --dev-local=false to discover and connect to your Tailscale machines.'
                : 'Install TailAssist or Tailscale on another device, or click Share Screen above to invite a guest via PIN.'}
            </p>
          </div>
        ) : orderedPeers.length === 0 ? (
          <div className="px-6 py-10 text-center text-xs text-ink-3">
            No machines match &ldquo;{searchQuery}&rdquo;.
          </div>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full border-collapse text-left">
              <thead>
                <tr className="border-b border-line text-[11px] font-medium text-ink-3">
                  <th className="py-2 pr-3 pl-6 font-medium">Machine</th>
                  <th className="px-3 py-2 font-medium">Tailscale IP</th>
                  <th className="px-3 py-2 font-medium">Status</th>
                  <th className="py-2 pr-6 pl-3 text-right font-medium">Action</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-line text-[13px]">
                {orderedPeers.map((peer) => {
                  const isSelf =
                    Boolean(hostName) && peer.hostname.toLowerCase() === hostName.toLowerCase();
                  return (
                    <tr key={peer.id} className="transition-colors hover:bg-surface">
                      <td className="py-3 pr-3 pl-6">
                        <div className="flex min-w-0 items-center gap-3">
                          <span
                            className={`inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-md border border-line bg-surface text-ink-2 ${
                              peer.online ? '' : 'opacity-50'
                            }`}
                          >
                            <PeerOsIcon os={peer.os} />
                          </span>
                          <div className="min-w-0">
                            <div className="flex items-center gap-1.5">
                              <span
                                className={`truncate font-medium ${
                                  peer.online ? 'text-ink' : 'text-ink-2'
                                }`}
                              >
                                {peer.hostname}
                              </span>
                              {isSelf && (
                                <span className="rounded border border-line bg-surface px-1.5 py-0.5 text-[10px] font-medium text-ink-2">
                                  This device
                                </span>
                              )}
                            </div>
                            <p className="truncate text-[11.5px] text-ink-3">
                              {peer.os || 'Unknown OS'}
                              {peer.dns_name ? ` · ${peer.dns_name}` : ''}
                            </p>
                          </div>
                        </div>
                      </td>

                      <td className="whitespace-nowrap px-3 py-3 font-mono text-xs text-ink-2">
                        {peer.tailnet_ips?.[0] ?? '—'}
                      </td>

                      <td className="whitespace-nowrap px-3 py-3 text-xs">
                        <span
                          className={`inline-flex items-center gap-1.5 ${
                            peer.online ? 'text-ink' : 'text-ink-3'
                          }`}
                        >
                          <span
                            className={`h-1.5 w-1.5 rounded-full ${
                              peer.online ? 'bg-live' : 'bg-ink-3 opacity-50'
                            }`}
                          />
                          {peer.online ? 'Online' : 'Offline'}
                        </span>
                      </td>

                      <td className="whitespace-nowrap py-3 pr-6 pl-3 text-right">
                        {peer.online && (peer.dns_name || peer.tailnet_ips?.[0]) ? (
                          <div className="inline-flex items-center justify-end gap-1.5">
                            {!isSelf && agentReady && (
                              <button
                                type="button"
                                disabled={connectingPeerId === peer.id}
                                onClick={async () => {
                                  setConnectingPeerId(peer.id);
                                  setLocalError(null);
                                  try {
                                    await onConnectPeer(peer);
                                  } catch (err) {
                                    setLocalError(
                                      err instanceof Error
                                        ? err.message
                                        : `Unable to reach ${peer.hostname}`,
                                    );
                                  } finally {
                                    setConnectingPeerId(null);
                                  }
                                }}
                                className="ta-control-shadow inline-flex h-7 items-center gap-1 rounded-md border border-line-strong bg-surface px-2.5 text-xs font-medium text-ink transition hover:border-accent hover:bg-surface-hover disabled:opacity-50"
                              >
                                {connectingPeerId === peer.id ? 'Probing…' : 'Connect'}
                              </button>
                            )}
                            {peer.dns_name && (
                              <a
                                href={`https://${peer.dns_name}`}
                                target="_blank"
                                rel="noreferrer"
                                title={`Open ${peer.dns_name} in browser`}
                                className="inline-flex h-7 w-7 items-center justify-center rounded-md border border-line bg-canvas text-ink-3 transition hover:bg-surface hover:text-ink"
                              >
                                <ExternalLink className="h-3.5 w-3.5" />
                              </a>
                            )}
                          </div>
                        ) : (
                          <span className="text-xs text-ink-3">Offline</span>
                        )}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </section>

      {/* Quiet Workbench Footer */}
      <footer className="mt-auto flex flex-wrap items-center justify-between gap-2 border-t border-line bg-rail px-6 py-2.5 text-[11.5px] text-ink-3">
        <div className="flex flex-wrap items-center gap-1.5">
          <span>Panic revoke remote control:</span>
          <kbd className="rounded border border-line-strong bg-surface px-1.5 py-0.5 font-mono text-[10px] text-ink-2">
            Ctrl
          </kbd>
          <kbd className="rounded border border-line-strong bg-surface px-1.5 py-0.5 font-mono text-[10px] text-ink-2">
            Alt
          </kbd>
          <kbd className="rounded border border-line-strong bg-surface px-1.5 py-0.5 font-mono text-[10px] text-ink-2">
            Shift
          </kbd>
          <kbd className="rounded border border-line-strong bg-surface px-1.5 py-0.5 font-mono text-[10px] text-ink-2">
            ⌫
          </kbd>
        </div>

        <span className="font-mono text-[11px] text-ink-3">
          {tailnetStatus?.funnel_active
            ? 'Funnel: Active'
            : tailnetStatus?.capabilities?.funnel_capable
              ? 'Funnel: Ready'
              : tailnetStatus?.mode === 'dev-local'
                ? 'Mode: Local'
                : 'Mode: Tailnet'}
        </span>
      </footer>
    </div>
  );
}
