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
  LogIn,
  Monitor,
  MonitorUp,
  MousePointer2,
  Search,
  Server,
  ShieldCheck,
  Smartphone,
  Trash2,
} from 'lucide-react';
import { useMemo, useState } from 'react';
import { api } from '../../lib/api';
import { buildRemoteProxyPrefix, parseJoinTarget } from '../../lib/remoteTarget';
import type { JoinModalResult } from './JoinSessionModal';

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
  onConnectTarget?: (target: string, pin?: string) => Promise<void>;
  onResolveJoin?: (result: JoinModalResult) => void;
}

function formatPin(pin?: string): string {
  if (!pin) return '—';
  const digits = pin.replace(/\D/g, '');
  if (digits.length === 6) return `${digits.slice(0, 3)} ${digits.slice(3)}`;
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
  onConnectTarget,
  onResolveJoin,
}: HomeViewProps) {
  const [starting, setStarting] = useState(false);
  const [busyId, setBusyId] = useState<string | null>(null);
  const [connectingPeerId, setConnectingPeerId] = useState<string | null>(null);
  const [copiedId, setCopiedId] = useState<string | null>(null);
  const [localError, setLocalError] = useState<string | null>(null);
  const [searchQuery, setSearchQuery] = useState('');

  // TeamViewer-style "Control Remote Computer" inline fields
  const [partnerTarget, setPartnerTarget] = useState('');
  const [partnerPin, setPartnerPin] = useState('');
  const [connectingPartner, setConnectingPartner] = useState(false);
  const [openingSettings, setOpeningSettings] = useState(false);

  const isMacHost = (health?.host_os ?? '').toLowerCase().includes('darwin');

  const handleOpenInputSettings = async () => {
    if (openingSettings) return;
    setOpeningSettings(true);
    setLocalError(null);
    try {
      await api.openSystemSettings('accessibility');
      window.setTimeout(() => void onRefresh(), 2000);
    } catch (err) {
      setLocalError(
        err instanceof Error ? err.message : 'Unable to open System Settings automatically.',
      );
    } finally {
      setOpeningSettings(false);
    }
  };

  const agentReady = health?.status === 'ok';
  const needsTailscaleLogin = tailnetStatus?.mode === 'tailnet' && !tailnetStatus.ready;
  const defaultMode = tailnetStatus?.funnel_active ? 'guest_funnel' : 'private_tailnet';
  const hostName = tailnetStatus?.hostname ?? health?.hostname ?? '';
  const selfAddress =
    tailnetStatus?.magic_dns_name || tailnetStatus?.tailnet_ips?.[0] || hostName || '127.0.0.1';
  const selfIP = tailnetStatus?.tailnet_ips?.[0] ?? '';
  const activeRoom = rooms[0] ?? null;

  const handleStartRemoteAssist = async (autoShare: boolean) => {
    if (starting) return;
    setStarting(true);
    setLocalError(null);
    try {
      const hostLabel = tailnetStatus?.hostname ?? health?.hostname ?? 'TailAssist';
      const created = await api.createRoom({
        title: `${hostLabel} Remote Assist`,
        mode: defaultMode,
      });
      await onRefresh();
      onOpenSession(created.room.id, autoShare);
    } catch (err) {
      setLocalError(err instanceof Error ? err.message : 'Unable to start remote assist session');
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

  const handlePartnerConnect = async (e: React.FormEvent) => {
    e.preventDefault();
    const raw = partnerTarget.trim();
    if (!raw || connectingPartner) return;
    setConnectingPartner(true);
    setLocalError(null);
    try {
      const parsed = parseJoinTarget(raw);
      if (parsed && parsed.kind !== 'direct_host' && onResolveJoin) {
        if (parsed.kind === 'b2b_room') {
          onResolveJoin({
            kind: 'b2b_room',
            roomId: parsed.roomId,
            token: parsed.token,
            signalBaseURL: parsed.signalBaseURL,
            pin: parsed.pin ?? (partnerPin.replace(/\D/g, '') || undefined),
          });
          return;
        }
        if (parsed.kind === 'b2b_code') {
          onResolveJoin({ kind: 'b2b_code', offerCode: parsed.code });
          return;
        }
        if (parsed.kind === 'desktop_room') {
          let proxyPrefix = buildRemoteProxyPrefix(parsed.scheme, parsed.host);
          if (agentReady) {
            try {
              const probe = await api.probeRemoteHost(`${parsed.scheme}://${parsed.host}`);
              if (probe.reachable && probe.proxy_prefix) {
                proxyPrefix = probe.proxy_prefix;
              }
            } catch {
              // fallback to default prefix
            }
          }
          onResolveJoin({
            kind: 'desktop_room',
            proxyPrefix,
            hostLabel: parsed.host,
            roomId: parsed.roomId,
            token: parsed.token,
            pin: parsed.pin ?? (partnerPin.replace(/\D/g, '') || undefined),
          });
          return;
        }
      }

      if (onConnectTarget) {
        await onConnectTarget(raw, partnerPin);
      } else {
        onOpenJoinModal();
      }
    } catch (err) {
      setLocalError(err instanceof Error ? err.message : `Unable to connect to ${raw}`);
    } finally {
      setConnectingPartner(false);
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
      {/* Zero-CLI Tailscale Sign-In Row (shown only when needed) */}
      {needsTailscaleLogin && (
        <section className="flex flex-wrap items-center justify-between gap-3 border-b border-line bg-accent-soft px-6 py-3">
          <div className="space-y-0.5">
            <h2 className="text-xs font-semibold text-ink">Sign in with Tailscale</h2>
            <p className="text-xs text-ink-2">
              Sign in once to connect directly to your computers over private WireGuard — no
              terminal needed.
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
              No local Desktop App detected — start a Browser P2P session or join an invite link.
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

      {/* TeamViewer-Style Dual Workbench: Allow Remote Control | Control Remote Computer */}
      <section className="grid gap-4 border-b border-line p-6 lg:grid-cols-2">
        {/* Left Card: This Computer (Allow Remote Control) */}
        <div className="flex flex-col justify-between rounded-xl border border-line-strong bg-rail p-5">
          <div className="space-y-3">
            <div className="flex items-start justify-between gap-3">
              <div>
                <h1 className="text-[15px] font-semibold tracking-tight text-ink">
                  Allow Remote Control
                </h1>
                <p className="mt-0.5 text-xs text-ink-2">
                  Let another TailAssist device view and control this computer with your approval.
                </p>
              </div>
              {health?.input_ready ? (
                <span className="inline-flex shrink-0 items-center gap-1.5 rounded-full border border-live/30 bg-live-soft px-2 py-0.5 font-mono text-[10.5px] text-live-text">
                  <span className="h-1.5 w-1.5 rounded-full bg-live" />
                  Control Ready
                </span>
              ) : (
                <button
                  type="button"
                  disabled={openingSettings}
                  onClick={() => void handleOpenInputSettings()}
                  title="Open Accessibility Settings"
                  className="inline-flex shrink-0 items-center gap-1.5 rounded-full border border-warn/40 bg-warn-soft px-2.5 py-0.5 font-mono text-[10.5px] text-warn-text transition hover:bg-warn/25 disabled:opacity-60"
                >
                  <span className="h-1.5 w-1.5 rounded-full bg-warn" />
                  Input Setup
                </button>
              )}
            </div>

            {/* Your Device Address / ID */}
            <div className="grid gap-2.5 sm:grid-cols-2">
              <div className="rounded-lg border border-line bg-inset px-3 py-2.5">
                <span className="block text-[10.5px] font-medium uppercase tracking-wider text-ink-3">
                  Your Computer ID
                </span>
                <div className="mt-1 flex items-center justify-between gap-2">
                  <span className="truncate font-mono text-xs font-semibold text-ink">
                    {selfAddress}
                  </span>
                  <button
                    type="button"
                    onClick={() => void handleCopy('self-id', selfAddress)}
                    title="Copy computer address"
                    className="shrink-0 rounded p-1 text-ink-3 transition hover:bg-surface hover:text-ink"
                  >
                    {copiedId === 'self-id' ? (
                      <Check className="h-3.5 w-3.5 text-live-text" />
                    ) : (
                      <Copy className="h-3.5 w-3.5" />
                    )}
                  </button>
                </div>
                {selfIP && selfIP !== selfAddress && (
                  <p className="mt-0.5 font-mono text-[10.5px] text-ink-3">{selfIP}</p>
                )}
              </div>

              <div className="rounded-lg border border-line bg-inset px-3 py-2.5">
                <span className="block text-[10.5px] font-medium uppercase tracking-wider text-ink-3">
                  Session PIN
                </span>
                {activeRoom ? (
                  <div className="mt-1 flex items-center justify-between gap-2">
                    <span className="font-mono text-base font-bold tracking-widest text-accent-text">
                      {formatPin(activeRoom.pin)}
                    </span>
                    <button
                      type="button"
                      onClick={() =>
                        void handleCopy(
                          'pin',
                          activeRoom.pin ?? api.shareURL(activeRoom, tailnetStatus),
                        )
                      }
                      title="Copy 6-digit PIN"
                      className="shrink-0 rounded p-1 text-ink-3 transition hover:bg-surface hover:text-ink"
                    >
                      {copiedId === 'pin' ? (
                        <Check className="h-3.5 w-3.5 text-live-text" />
                      ) : (
                        <Copy className="h-3.5 w-3.5" />
                      )}
                    </button>
                  </div>
                ) : (
                  <p className="mt-1.5 text-xs text-ink-3">Starts on demand or peer connect</p>
                )}
              </div>
            </div>

            {health && !health.input_ready && health.input_hint && (
              <div className="flex flex-wrap items-center justify-between gap-2.5 rounded-md border border-warn/30 bg-warn-soft/60 px-3 py-2 text-[11px] text-warn-text">
                <span className="min-w-0 flex-1 leading-relaxed">{health.input_hint}</span>
                <button
                  type="button"
                  disabled={openingSettings}
                  onClick={() => void handleOpenInputSettings()}
                  className="inline-flex h-7 shrink-0 items-center gap-1.5 rounded-md border border-warn/50 bg-warn/20 px-2.5 text-[11px] font-semibold text-warn-text transition hover:bg-warn/30 disabled:opacity-60"
                >
                  <ExternalLink className="h-3 w-3" />
                  {openingSettings
                    ? 'Opening…'
                    : isMacHost
                      ? 'Open Accessibility Settings'
                      : 'Open System Settings'}
                </button>
              </div>
            )}
          </div>

          <div className="mt-4 flex flex-wrap items-center gap-2">
            {activeRoom ? (
              <>
                <button
                  type="button"
                  onClick={() => onOpenSession(activeRoom.id, false)}
                  className="ta-primary-shadow inline-flex h-8 items-center gap-1.5 rounded-md bg-accent px-3.5 text-xs font-medium text-accent-ink transition hover:bg-accent-hover"
                >
                  <MonitorUp className="h-3.5 w-3.5" />
                  Open Remote Session
                </button>
                <button
                  type="button"
                  onClick={() => void handleCopy('link', api.shareURL(activeRoom, tailnetStatus))}
                  className="ta-control-shadow inline-flex h-8 items-center gap-1.5 rounded-md border border-line-strong bg-surface px-3 text-xs font-medium text-ink transition hover:bg-surface-hover"
                >
                  {copiedId === 'link' ? (
                    <Check className="h-3.5 w-3.5 text-live-text" />
                  ) : (
                    <Copy className="h-3.5 w-3.5 text-ink-3" />
                  )}
                  {copiedId === 'link' ? 'Copied Invite' : 'Copy Invite Link'}
                </button>
                <button
                  type="button"
                  disabled={busyId === activeRoom.id}
                  onClick={() => void handleEndRoom(activeRoom.id)}
                  aria-label="End session"
                  title="End session"
                  className="inline-flex h-8 items-center gap-1 rounded-md px-2.5 text-xs text-danger-text transition hover:bg-danger-soft disabled:opacity-50"
                >
                  <Trash2 className="h-3.5 w-3.5" />
                  End
                </button>
              </>
            ) : (
              agentReady && (
                <button
                  type="button"
                  disabled={starting}
                  onClick={() => void handleStartRemoteAssist(true)}
                  className="ta-primary-shadow inline-flex h-8 items-center gap-1.5 rounded-md bg-accent px-3.5 text-xs font-medium text-accent-ink transition hover:bg-accent-hover disabled:opacity-50"
                >
                  <MonitorUp className="h-3.5 w-3.5" />
                  {starting ? 'Starting...' : 'Start Remote Assist'}
                </button>
              )
            )}
          </div>
        </div>

        {/* Right Card: Control a Remote Computer */}
        <div className="flex flex-col justify-between rounded-xl border border-line-strong bg-rail p-5">
          <div className="space-y-3">
            <div className="flex items-start justify-between gap-3">
              <div>
                <h2 className="text-[15px] font-semibold tracking-tight text-ink">
                  Control Remote Computer
                </h2>
                <p className="mt-0.5 text-xs text-ink-2">
                  Enter a partner’s computer ID, Tailscale IP, or invite link to connect directly
                  inside this app.
                </p>
              </div>
              <ShieldCheck className="h-4 w-4 shrink-0 text-accent-text" />
            </div>

            <form onSubmit={(e) => void handlePartnerConnect(e)} className="space-y-2.5">
              <div className="grid gap-2 sm:grid-cols-[minmax(0,1fr)_124px]">
                <div>
                  <label
                    htmlFor="partner-target-input"
                    className="block text-[11px] font-medium text-ink-2"
                  >
                    Partner ID / Tailscale Host / Invite Link
                  </label>
                  <input
                    id="partner-target-input"
                    type="text"
                    value={partnerTarget}
                    onChange={(e) => setPartnerTarget(e.target.value)}
                    placeholder="tailassist-1.tailabc123.ts.net or 100.x.y.z"
                    className="mt-1 h-8 w-full rounded-md border border-line-strong bg-inset px-2.5 font-mono text-xs text-ink placeholder:text-ink-3 focus:border-accent focus:outline-none"
                  />
                </div>
                <div>
                  <label
                    htmlFor="partner-pin-input"
                    className="block text-[11px] font-medium text-ink-2"
                  >
                    PIN (optional)
                  </label>
                  <input
                    id="partner-pin-input"
                    type="text"
                    inputMode="numeric"
                    maxLength={7}
                    value={partnerPin}
                    onChange={(e) => setPartnerPin(e.target.value)}
                    placeholder="123456"
                    className="mt-1 h-8 w-full rounded-md border border-line-strong bg-inset px-2.5 font-mono text-xs text-ink placeholder:text-ink-3 focus:border-accent focus:outline-none"
                  />
                </div>
              </div>

              <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
                <button
                  type="submit"
                  disabled={connectingPartner || !partnerTarget.trim()}
                  className="ta-primary-shadow inline-flex h-8 items-center gap-1.5 rounded-md bg-accent px-4 text-xs font-medium text-accent-ink transition hover:bg-accent-hover disabled:opacity-45"
                >
                  <MousePointer2 className="h-3.5 w-3.5" />
                  {connectingPartner ? 'Connecting…' : 'Connect'}
                  <ArrowRight className="h-3.5 w-3.5" />
                </button>

                <button
                  type="button"
                  onClick={onStartBrowserP2P}
                  className="inline-flex h-7 items-center gap-1.5 rounded-md px-2.5 text-[11.5px] font-medium text-ink-2 transition hover:bg-surface hover:text-ink"
                >
                  <Globe className="h-3.5 w-3.5 text-ink-3" />
                  Browser P2P (No App)
                </button>
              </div>
            </form>
          </div>
        </div>
      </section>

      {/* Tailnet Machines Table — 1-Click Direct In-App Connect */}
      <section className="flex flex-1 flex-col">
        <div className="flex flex-wrap items-center justify-between gap-3 px-6 pt-4 pb-2.5">
          <div className="flex items-baseline gap-2">
            <h2 className="text-[13px] font-semibold text-ink">Your Tailnet Computers</h2>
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
                placeholder="Filter computer or IP..."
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
                ? 'Launch TailAssist in tailnet mode to discover and connect to your computers directly.'
                : 'Open TailAssist on another computer signed into the same Tailscale account, or click Start Remote Assist above.'}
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
                  <th className="py-2 pr-3 pl-6 font-medium">Computer</th>
                  <th className="px-3 py-2 font-medium">Tailscale IP</th>
                  <th className="px-3 py-2 font-medium">Status</th>
                  <th className="py-2 pr-6 pl-3 text-right font-medium">Remote Control</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-line text-[13px]">
                {orderedPeers.map((peer) => {
                  const isSelf =
                    (Boolean(tailnetStatus?.magic_dns_name) &&
                      Boolean(peer.dns_name) &&
                      peer.dns_name?.toLowerCase() ===
                        tailnetStatus?.magic_dns_name?.toLowerCase()) ||
                    (Boolean(selfIP) && Boolean(peer.tailnet_ips?.includes(selfIP)));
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
                                  This computer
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
                          !isSelf && agentReady ? (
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
                                      : `Unable to connect to ${peer.hostname}`,
                                  );
                                } finally {
                                  setConnectingPeerId(null);
                                }
                              }}
                              className="ta-primary-shadow inline-flex h-7 items-center gap-1.5 rounded-md bg-accent px-3 text-xs font-medium text-accent-ink transition hover:bg-accent-hover disabled:opacity-50"
                            >
                              <MousePointer2 className="h-3 w-3" />
                              {connectingPeerId === peer.id ? 'Connecting…' : 'Connect'}
                            </button>
                          ) : (
                            <span className="text-xs text-ink-3">
                              {isSelf ? 'This computer' : 'Ready'}
                            </span>
                          )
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
