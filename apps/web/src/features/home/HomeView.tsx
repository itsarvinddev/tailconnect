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
  KeyRound,
  Laptop,
  Lock,
  Monitor,
  MousePointer2,
  Radio,
  Search,
  Server,
  ShieldCheck,
  Smartphone,
  Trash2,
  Video,
} from 'lucide-react';
import { useCallback, useMemo, useState } from 'react';
import { MacControlLimit } from '../../components/capture/MacControlLimit';
import { NetworkToolsPanel } from '../../components/network/NetworkToolsPanel';
import { SetupChecklistCard } from '../../components/onboarding/SetupChecklistCard';
import { api } from '../../lib/api';
import { macControlLimit } from '../../lib/hostServices';
import { buildRemoteProxyPrefix, getApiBasePath, parseJoinTarget } from '../../lib/remoteTarget';
import type { SavedTailcatHost } from '../../lib/savedTailcat';
import type { JoinModalResult } from './JoinSessionModal';
import { canShowMacUnlock, MacUnlockAction } from './MacUnlockAction';

interface HomeViewProps {
  health: HealthResponse | null;
  tailnetStatus: TailnetStatusResponse | null;
  peers: TailnetPeer[];
  savedTailcatHosts?: SavedTailcatHost[];
  rooms: Room[];
  error: string | null;
  onRefresh: () => Promise<void>;
  onOpenSession: (roomId: string, autoShare?: boolean) => void;
  onOpenJoinModal: () => void;
  onConnectPeer: (peer: TailnetPeer) => Promise<void>;
  /** Resolves with a short notice when the session opened somewhere other than this window. */
  onDirectRemotePeer?: (peer: TailnetPeer) => Promise<string | undefined>;
  onConnectTarget?: (target: string, pin?: string) => Promise<void>;
  onConnectTailcat?: (
    address: string,
    opts?: { pin?: string; roomId?: string; token?: string; label?: string },
  ) => Promise<void>;
  onRemoveSavedTailcat?: (address: string) => void;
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
  savedTailcatHosts = [],
  rooms,
  error,
  onRefresh,
  onOpenSession,
  onOpenJoinModal,
  onConnectPeer,
  onDirectRemotePeer,
  onConnectTarget,
  onConnectTailcat,
  onRemoveSavedTailcat,
  onResolveJoin,
}: HomeViewProps) {
  const [starting, setStarting] = useState(false);
  const [sharingP2P, setSharingP2P] = useState(false);
  const [p2pNotice, setP2PNotice] = useState<string | null>(null);
  const [connectingSavedAddr, setConnectingSavedAddr] = useState<string | null>(null);
  const [busyId, setBusyId] = useState<string | null>(null);
  const [connectingPeerId, setConnectingPeerId] = useState<string | null>(null);
  const [directRemotePeerId, setDirectRemotePeerId] = useState<string | null>(null);
  const [copiedId, setCopiedId] = useState<string | null>(null);
  const [localError, setLocalError] = useState<string | null>(null);
  const [deviceNotice, setDeviceNotice] = useState<string | null>(null);
  const [searchQuery, setSearchQuery] = useState('');
  const [showAllDevices, setShowAllDevices] = useState(false);
  const [requirePinPref, setRequirePinPref] = useState<boolean>(() => {
    try {
      const saved = window.localStorage.getItem('tailassist.require_pin');
      return saved === null ? true : saved === 'true';
    } catch {
      return true;
    }
  });
  const [togglingPin, setTogglingPin] = useState(false);
  const [publicInvitePref, setPublicInvitePref] = useState<boolean>(() => {
    try {
      const saved = window.localStorage.getItem('tailassist.public_invite');
      return saved === null ? true : saved === 'true';
    } catch {
      return true;
    }
  });
  const [togglingFunnel, setTogglingFunnel] = useState(false);

  // TeamViewer-style "Control Remote Computer" inline fields
  const [partnerTarget, setPartnerTarget] = useState('');
  const [partnerPin, setPartnerPin] = useState('');
  const [connectingPartner, setConnectingPartner] = useState(false);
  const [openingSettings, setOpeningSettings] = useState(false);

  const isMacHost = (health?.host_os ?? '').toLowerCase().includes('darwin');
  const controlLimit = macControlLimit(health?.input_backend, health?.input_ready);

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
  const isTailnetReady = tailnetStatus?.mode === 'tailnet' && Boolean(tailnetStatus.ready);
  const funnelActive = Boolean(tailnetStatus?.funnel_active);
  const magicDNSEnabled = Boolean(tailnetStatus?.capabilities?.magic_dns_enabled);
  const httpsEnabled = Boolean(tailnetStatus?.capabilities?.https_enabled);
  const funnelCapable = Boolean(tailnetStatus?.capabilities?.funnel_capable);
  const funnelReadyToEnable = isTailnetReady && magicDNSEnabled && httpsEnabled && funnelCapable;
  const hostName = tailnetStatus?.hostname ?? health?.hostname ?? '';
  const hostDisplayName =
    tailnetStatus?.self_display_name?.trim() ||
    (tailnetStatus?.self_login?.split('@')[0]?.trim() ?? '') ||
    (hostName && hostName.toLowerCase() !== 'tailassist' ? hostName : 'TailAssist');
  const selfAddress =
    tailnetStatus?.magic_dns_name || tailnetStatus?.tailnet_ips?.[0] || hostName || '127.0.0.1';
  const selfIP = tailnetStatus?.tailnet_ips?.[0] ?? '';
  const activeRoom = rooms.find((r) => !r.direct_remote) ?? rooms[0] ?? null;
  const effectiveRequirePin = activeRoom ? activeRoom.require_pin !== false : requirePinPref;

  const handleToggleRequirePin = async (next: boolean) => {
    setRequirePinPref(next);
    try {
      window.localStorage.setItem('tailassist.require_pin', String(next));
    } catch {
      // ignore storage errors
    }
    if (!activeRoom || togglingPin) return;
    setTogglingPin(true);
    setLocalError(null);
    try {
      await api.updateRoomSettings(activeRoom.id, { require_pin: next });
      await onRefresh();
    } catch (err) {
      setLocalError(err instanceof Error ? err.message : 'Unable to update join code setting');
    } finally {
      setTogglingPin(false);
    }
  };

  const openExternalInDefaultBrowser = async (url: string) => {
    const host = window.location.hostname.toLowerCase();
    const isLocalHost =
      host === '127.0.0.1' || host === 'localhost' || host === '::1' || host === '[::1]';
    if (isLocalHost) {
      try {
        const res = await api.openExternalURL(url);
        if (res.opened) return;
      } catch {
        // Fallback to window.open if host default-browser launcher is unavailable.
      }
    }
    window.open(url, '_blank', 'noopener,noreferrer');
  };

  const handleToggleFunnel = async (enabled: boolean) => {
    if (togglingFunnel) return;
    setTogglingFunnel(true);
    setLocalError(null);
    setPublicInvitePref(enabled);
    try {
      window.localStorage.setItem('tailassist.public_invite', String(enabled));
    } catch {
      // ignore storage errors
    }
    try {
      await api.setTailnetFunnel({ enabled });
      await onRefresh();
    } catch (err) {
      setLocalError(
        err instanceof Error ? err.message : 'Unable to update Public Invite (Funnel) setting.',
      );
    } finally {
      setTogglingFunnel(false);
    }
  };

  const handleStartMeeting = async () => {
    if (starting) return;
    setStarting(true);
    setLocalError(null);
    try {
      let usePublicFunnel = funnelActive;
      if (!usePublicFunnel && funnelReadyToEnable && publicInvitePref) {
        try {
          const updated = await api.setTailnetFunnel({ enabled: true });
          usePublicFunnel = Boolean(updated.funnel_active);
        } catch {
          // Keep meeting creation working for same-tailnet devices even if Funnel fails to bind.
        }
      }
      const created = await api.createRoom({
        title: `${hostDisplayName} Meeting`,
        mode: usePublicFunnel ? 'guest_funnel' : 'private_tailnet',
        require_pin: requirePinPref,
        host_display_name: hostDisplayName,
      });
      await onRefresh();
      onOpenSession(created.room.id, false);
    } catch (err) {
      setLocalError(err instanceof Error ? err.message : 'Unable to start meeting');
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

  const handleQuickShareP2P = async () => {
    if (sharingP2P) return;
    setSharingP2P(true);
    setLocalError(null);
    setP2PNotice(null);
    try {
      let status = await api.getTailcatStatus();
      if (!status.enabled || !status.address) {
        status = await api.updateTailcat({ enabled: true });
      }
      if (!status.address) {
        throw new Error('Unable to generate a P2P share code.');
      }
      await handleCopy('p2p-code', status.address);
      setP2PNotice(
        status.require_approval
          ? 'P2P code copied — anyone who connects will knock for your approval.'
          : 'Unattended P2P code copied — keep private for your own devices.',
      );
    } catch (err) {
      setLocalError(
        err instanceof Error ? err.message : 'Unable to start zero-account P2P sharing',
      );
    } finally {
      setSharingP2P(false);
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
      if (parsed && parsed.kind === 'desktop_room' && onResolveJoin) {
        let proxyPrefix = buildRemoteProxyPrefix(parsed.scheme, parsed.host);
        let hostLabel = parsed.host;
        if (agentReady) {
          const probe = await api.probeRemoteHost(`${parsed.scheme}://${parsed.host}`);
          if (!probe.reachable || !probe.proxy_prefix) {
            setLocalError(
              probe.error ||
                `Could not reach ${parsed.host}. Make sure TailAssist is open on that computer and Public Invite (Funnel) is enabled if connecting across different Tailscale accounts.`,
            );
            return;
          }
          proxyPrefix = probe.proxy_prefix;
          if (probe.target) {
            hostLabel = probe.target;
          }
        }
        onResolveJoin({
          kind: 'desktop_room',
          proxyPrefix,
          hostLabel,
          roomId: parsed.roomId,
          token: parsed.token,
          pin: parsed.pin ?? (partnerPin.replace(/\D/g, '') || undefined),
        });
        return;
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

  const isPeerSelf = useCallback(
    (peer: TailnetPeer) =>
      Boolean(peer.is_current_machine) ||
      (Boolean(tailnetStatus?.magic_dns_name) &&
        Boolean(peer.dns_name) &&
        peer.dns_name?.toLowerCase() === tailnetStatus?.magic_dns_name?.toLowerCase()) ||
      (Boolean(selfIP) && Boolean(peer.tailnet_ips?.includes(selfIP))),
    [tailnetStatus?.magic_dns_name, selfIP],
  );

  const controllablePeers = useMemo(
    () => peers.filter((p) => !isPeerSelf(p) && Boolean(p.is_tailassist)),
    [peers, isPeerSelf],
  );
  const visibleBasePeers = showAllDevices ? peers : controllablePeers;
  const onlineVisiblePeers = useMemo(
    () => visibleBasePeers.filter((p) => p.online),
    [visibleBasePeers],
  );
  const hiddenDeviceCount = Math.max(0, peers.length - controllablePeers.length);

  const orderedPeers = useMemo(() => {
    const q = searchQuery.trim().toLowerCase();
    const list = [
      ...visibleBasePeers.filter((p) => p.online),
      ...visibleBasePeers.filter((p) => !p.online),
    ];
    if (!q) return list;
    return list.filter((p) => {
      const hay =
        `${p.machine_name ?? ''} ${p.hostname} ${p.os ?? ''} ${p.dns_name ?? ''} ${(p.tailnet_ips ?? []).join(' ')}`.toLowerCase();
      return hay.includes(q);
    });
  }, [visibleBasePeers, searchQuery]);

  return (
    <div className="flex flex-1 flex-col">
      {/* First-Run Guided Setup Checklist (auto-shows until Tailscale, Screen, & Control are ready) */}
      {agentReady && (
        <SetupChecklistCard
          health={health}
          tailnetStatus={tailnetStatus}
          onRefresh={onRefresh}
          onError={setLocalError}
        />
      )}

      {!agentReady && error ? (
        <section className="flex flex-wrap items-center justify-between gap-3 border-b border-line bg-accent-soft px-6 py-3">
          <div className="space-y-0.5">
            <h2 className="text-xs font-semibold text-ink">Join a Meeting</h2>
            <p className="text-xs text-ink-2">
              No local Desktop App detected — paste an invite link to join a TailAssist meeting
              directly in your browser.
            </p>
          </div>
          <div className="flex items-center gap-2">
            <button
              type="button"
              onClick={onOpenJoinModal}
              className="ta-primary-shadow inline-flex h-7 items-center gap-1.5 rounded-md bg-accent px-3 text-xs font-medium text-accent-ink transition hover:bg-accent-hover"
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
      {deviceNotice && (
        <div className="border-b border-line bg-live-soft px-6 py-2.5 text-xs text-live-text">
          {deviceNotice}
        </div>
      )}

      {/* Unified Dual Workbench: Start a Meeting | Join a Meeting */}
      <section className="grid gap-4 border-b border-line p-6 lg:grid-cols-2">
        {/* Left Card: Start a Meeting */}
        <div className="flex flex-col justify-between rounded-xl border border-line-strong bg-rail p-5">
          <div className="space-y-3">
            <div className="flex items-start justify-between gap-3">
              <div>
                <h1 className="text-[15px] font-semibold tracking-tight text-ink">
                  Start a Meeting
                </h1>
                <p className="mt-0.5 text-xs text-ink-2">
                  Start a Meet room where anyone can talk, share their screen, and allow remote
                  control in either direction.
                </p>
              </div>
              {controlLimit ? (
                <span className="rounded-full border border-warn/40 bg-warn-soft px-2 py-0.5 text-[10.5px] text-warn-text">
                  <MacControlLimit limit={controlLimit} />
                </span>
              ) : health?.input_ready ? (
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
                <div className="flex items-center justify-between gap-2">
                  <span className="text-[10.5px] font-medium uppercase tracking-wider text-ink-3">
                    Join Code (PIN)
                  </span>
                  <label className="inline-flex cursor-pointer items-center gap-1.5 text-[10.5px] font-medium text-ink-2">
                    <input
                      type="checkbox"
                      disabled={togglingPin}
                      checked={effectiveRequirePin}
                      onChange={(e) => void handleToggleRequirePin(e.target.checked)}
                      className="h-3 w-3 rounded border-line-strong bg-surface accent-accent"
                    />
                    Required
                  </label>
                </div>
                {activeRoom ? (
                  effectiveRequirePin ? (
                    <div className="mt-1 flex items-center justify-between gap-2">
                      <span className="font-mono text-base font-bold tracking-widest text-accent-text">
                        {formatPin(activeRoom.pin)}
                      </span>
                      <button
                        type="button"
                        onClick={() => void handleCopy('pin', activeRoom.pin ?? '')}
                        title="Copy 6-digit join code"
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
                    <p className="mt-1.5 inline-flex items-center gap-1 text-xs font-medium text-live-text">
                      <KeyRound className="h-3 w-3" />
                      No code required — link joins directly
                    </p>
                  )
                ) : (
                  <p className="mt-1.5 text-xs text-ink-3">
                    {requirePinPref
                      ? '6-digit code generated when meeting starts'
                      : 'Open invite link (no code required)'}
                  </p>
                )}
              </div>
            </div>

            {/* Cross-Account / External Guest Invite Scope (Tailscale Funnel) */}
            {isTailnetReady &&
              (funnelActive ? (
                <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-live/30 bg-live-soft/35 px-3 py-2 text-[11px]">
                  <div className="flex min-w-0 items-center gap-2 text-live-text">
                    <Globe className="h-3.5 w-3.5 shrink-0" />
                    <span className="truncate font-medium">
                      Public invite active — anyone (other Tailscale users &amp; browsers) can join
                    </span>
                  </div>
                  <button
                    type="button"
                    disabled={togglingFunnel}
                    onClick={() => void handleToggleFunnel(false)}
                    className="inline-flex h-6 shrink-0 items-center gap-1 rounded border border-line-strong bg-surface px-2 text-[10.5px] font-medium text-ink-2 transition hover:bg-surface-hover hover:text-ink disabled:opacity-50"
                  >
                    <Lock className="h-2.5 w-2.5" />
                    {togglingFunnel ? 'Updating…' : 'Tailnet only'}
                  </button>
                </div>
              ) : funnelReadyToEnable ? (
                <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-line bg-inset px-3 py-2 text-[11px]">
                  <div className="flex min-w-0 items-center gap-2 text-ink-2">
                    <Lock className="h-3.5 w-3.5 shrink-0 text-ink-3" />
                    <span className="truncate">
                      {activeRoom
                        ? 'Private invite (your Tailscale account only)'
                        : publicInvitePref
                          ? 'Public invite (Funnel) will auto-enable when meeting starts'
                          : 'Private invite (your Tailscale account only)'}
                    </span>
                  </div>
                  <button
                    type="button"
                    disabled={togglingFunnel}
                    onClick={() => void handleToggleFunnel(true)}
                    className="inline-flex h-6 shrink-0 items-center gap-1 rounded border border-accent-border bg-accent-soft px-2 text-[10.5px] font-semibold text-accent-text transition hover:bg-accent/20 disabled:opacity-50"
                  >
                    <Globe className="h-3 w-3" />
                    {togglingFunnel ? 'Enabling…' : 'Enable Public Link'}
                  </button>
                </div>
              ) : (
                <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-warn/30 bg-warn-soft/50 px-3 py-2 text-[11px] text-warn-text">
                  <span className="min-w-0 flex-1 leading-relaxed">
                    {!magicDNSEnabled || !httpsEnabled
                      ? 'Invite links only work on your Tailscale account right now. Enable MagicDNS & HTTPS once in Tailscale Admin to invite other users.'
                      : 'Invite links only work on your Tailscale account right now. Enable Funnel once in Tailscale Access Controls to invite other users.'}
                  </span>
                  <button
                    type="button"
                    onClick={() =>
                      void openExternalInDefaultBrowser(
                        !magicDNSEnabled || !httpsEnabled
                          ? 'https://login.tailscale.com/admin/dns'
                          : 'https://login.tailscale.com/admin/acls/file',
                      )
                    }
                    className="inline-flex h-6 shrink-0 items-center gap-1 rounded border border-warn/50 bg-warn/20 px-2 text-[10.5px] font-semibold text-warn-text transition hover:bg-warn/30"
                  >
                    <ExternalLink className="h-3 w-3" />
                    {!magicDNSEnabled || !httpsEnabled ? 'Tailscale DNS' : 'Tailscale ACLs'}
                  </button>
                </div>
              ))}

            {health && (controlLimit || !health.input_ready) && health.input_hint && (
              <div className="flex flex-wrap items-center justify-between gap-2.5 rounded-md border border-warn/30 bg-warn-soft/60 px-3 py-2 text-[11px] text-warn-text">
                <span className="min-w-0 flex-1 leading-relaxed">{health.input_hint}</span>
                {!controlLimit && (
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
                )}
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
                  <Video className="h-3.5 w-3.5" />
                  Open Meeting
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
                  {copiedId === 'link'
                    ? 'Copied Invite'
                    : activeRoom.mode === 'guest_funnel' && funnelActive
                      ? 'Copy Public Invite'
                      : 'Copy Invite Link'}
                </button>
                <button
                  type="button"
                  disabled={busyId === activeRoom.id}
                  onClick={() => void handleEndRoom(activeRoom.id)}
                  aria-label="End meeting"
                  title="End meeting"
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
                  onClick={() => void handleStartMeeting()}
                  className="ta-primary-shadow inline-flex h-8 items-center gap-1.5 rounded-md bg-accent px-3.5 text-xs font-medium text-accent-ink transition hover:bg-accent-hover disabled:opacity-50"
                >
                  <Video className="h-3.5 w-3.5" />
                  {starting ? 'Starting…' : 'Start Meeting'}
                </button>
              )
            )}
            {agentReady && (
              <button
                type="button"
                disabled={sharingP2P}
                onClick={() => void handleQuickShareP2P()}
                title="Share a zero-account Tailcat P2P code anyone can paste to connect across NATs"
                className="ta-control-shadow inline-flex h-8 items-center gap-1.5 rounded-md border border-line-strong bg-surface px-3 text-xs font-medium text-ink transition hover:bg-surface-hover disabled:opacity-50"
              >
                {copiedId === 'p2p-code' ? (
                  <Check className="h-3.5 w-3.5 text-live-text" />
                ) : (
                  <Radio className="h-3.5 w-3.5 text-accent-text" />
                )}
                {sharingP2P
                  ? 'Starting P2P…'
                  : copiedId === 'p2p-code'
                    ? 'P2P Code Copied'
                    : 'Share P2P Code'}
              </button>
            )}
          </div>
          {p2pNotice && <p className="mt-2 text-[11px] text-live-text">{p2pNotice}</p>}
        </div>

        {/* Right Card: Join a Meeting */}
        <div className="flex flex-col justify-between rounded-xl border border-line-strong bg-rail p-5">
          <div className="space-y-3">
            <div className="flex items-start justify-between gap-3">
              <div>
                <h2 className="text-[15px] font-semibold tracking-tight text-ink">
                  Join a Meeting
                </h2>
                <p className="mt-0.5 text-xs text-ink-2">
                  Paste any tc… P2P code, Tailscale host/IP, or invite link to connect directly
                  inside this app — works with strangers or your own machines.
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
                    P2P Code (tc…) / Tailscale Host / Invite Link
                  </label>
                  <input
                    id="partner-target-input"
                    type="text"
                    value={partnerTarget}
                    onChange={(e) => setPartnerTarget(e.target.value)}
                    placeholder="tc… P2P code, host.ts.net, 100.x.y.z, or link"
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
                  <Video className="h-3.5 w-3.5" />
                  {connectingPartner ? 'Joining…' : 'Join'}
                  <ArrowRight className="h-3.5 w-3.5" />
                </button>
              </div>
            </form>
          </div>
        </div>
      </section>

      {/* Tailnet Machines Table — 1-Click Direct In-App Connect */}
      <section className="flex flex-1 flex-col">
        <div className="flex flex-wrap items-center justify-between gap-3 px-6 pt-4 pb-2.5">
          <div className="flex flex-wrap items-center gap-2">
            <h2 className="text-[13px] font-semibold text-ink">
              {showAllDevices ? 'All Tailnet Computers' : 'Your TailAssist Computers'}
            </h2>
            <span className="font-mono text-[11.5px] text-ink-3">
              {onlineVisiblePeers.length} online / {visibleBasePeers.length}
            </span>
            {agentReady &&
              canShowMacUnlock(health.host_os, window.location.hostname, getApiBasePath()) && (
                <MacUnlockAction
                  busy={health.active_rooms > 0 || rooms.some((room) => !room.closed)}
                />
              )}
          </div>

          {peers.length > 0 && (
            <div className="flex flex-wrap items-center gap-2">
              {hiddenDeviceCount > 0 && (
                <button
                  type="button"
                  aria-pressed={showAllDevices}
                  onClick={() => setShowAllDevices((v) => !v)}
                  className={`inline-flex h-7 items-center gap-1.5 rounded-md border px-2.5 text-[11px] font-medium transition ${
                    showAllDevices
                      ? 'border-accent-border bg-accent-soft text-accent-text'
                      : 'border-line-strong bg-surface text-ink-2 hover:bg-surface-hover hover:text-ink'
                  }`}
                >
                  {showAllDevices ? 'Controllable only' : `Show all devices (${peers.length})`}
                </button>
              )}
              <div className="relative w-full max-w-[220px] sm:w-[220px]">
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
                : 'Open TailAssist on another computer signed into the same Tailscale account, or click Start Meeting above.'}
            </p>
          </div>
        ) : orderedPeers.length === 0 ? (
          <div className="mx-6 my-4 rounded-lg border border-dashed border-line-strong bg-rail px-6 py-8 text-center">
            {searchQuery.trim() ? (
              <p className="text-xs text-ink-3">No machines match &ldquo;{searchQuery}&rdquo;.</p>
            ) : (
              <div className="space-y-2">
                <p className="text-[13px] font-medium text-ink">
                  No other TailAssist computers detected yet
                </p>
                <p className="text-xs text-ink-2">
                  Open TailAssist on your other Mac, Linux, or Windows computer signed into the same
                  Tailscale account to take instant remote control.
                </p>
                {hiddenDeviceCount > 0 && (
                  <button
                    type="button"
                    onClick={() => setShowAllDevices(true)}
                    className="mt-1 inline-flex h-7 items-center rounded-md border border-line-strong bg-surface px-3 text-xs font-medium text-ink transition hover:bg-surface-hover"
                  >
                    Show all {peers.length} Tailnet devices
                  </button>
                )}
              </div>
            )}
          </div>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full border-collapse text-left">
              <thead>
                <tr className="border-b border-line text-[11px] font-medium text-ink-3">
                  <th className="py-2 pr-3 pl-6 font-medium">Computer</th>
                  <th className="px-3 py-2 font-medium">Tailscale IP</th>
                  <th className="px-3 py-2 font-medium">Status</th>
                  <th className="py-2 pr-6 pl-3 text-right font-medium">Actions</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-line text-[13px]">
                {orderedPeers.map((peer) => {
                  const isSelf = isPeerSelf(peer);
                  const isOwnDevice =
                    !isSelf &&
                    Boolean(tailnetStatus?.self_login) &&
                    Boolean(peer.login_name) &&
                    peer.login_name?.toLowerCase() === tailnetStatus?.self_login?.toLowerCase();
                  const isControllable = !isSelf && Boolean(peer.is_tailassist);
                  const displayTitle = peer.machine_name?.trim() || peer.hostname;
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
                                {displayTitle}
                              </span>
                              {isSelf && (
                                <span className="rounded border border-line bg-surface px-1.5 py-0.5 text-[10px] font-medium text-ink-2">
                                  This computer
                                </span>
                              )}
                              {isOwnDevice && isControllable && (
                                <span className="rounded border border-accent-border/60 bg-accent-soft px-1.5 py-0.5 text-[10px] font-medium text-accent-text">
                                  Your device
                                </span>
                              )}
                              {!isSelf && !isControllable && (
                                <span className="rounded border border-line bg-inset px-1.5 py-0.5 text-[10px] font-medium text-ink-3">
                                  No TailAssist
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
                          isControllable && agentReady ? (
                            <div className="inline-flex items-center justify-end gap-1.5">
                              {isOwnDevice && onDirectRemotePeer && (
                                <button
                                  type="button"
                                  disabled={
                                    directRemotePeerId === peer.id || connectingPeerId === peer.id
                                  }
                                  title="Take instant direct remote control of your own device without joining a meeting"
                                  onClick={async () => {
                                    setDirectRemotePeerId(peer.id);
                                    setLocalError(null);
                                    try {
                                      const notice = await onDirectRemotePeer(peer);
                                      if (notice) {
                                        setDeviceNotice(notice);
                                        window.setTimeout(
                                          () =>
                                            setDeviceNotice((curr) =>
                                              curr === notice ? null : curr,
                                            ),
                                          3000,
                                        );
                                      }
                                    } catch (err) {
                                      setLocalError(
                                        err instanceof Error
                                          ? err.message
                                          : `Unable to start direct remote access to ${displayTitle}`,
                                      );
                                    } finally {
                                      setDirectRemotePeerId(null);
                                    }
                                  }}
                                  className="ta-primary-shadow inline-flex h-7 items-center gap-1.5 rounded-md bg-accent px-2.5 text-xs font-medium text-accent-ink transition hover:bg-accent-hover disabled:opacity-50"
                                >
                                  <MousePointer2 className="h-3 w-3" />
                                  {directRemotePeerId === peer.id ? 'Connecting…' : 'Remote Access'}
                                </button>
                              )}
                              <button
                                type="button"
                                disabled={
                                  connectingPeerId === peer.id || directRemotePeerId === peer.id
                                }
                                onClick={async () => {
                                  setConnectingPeerId(peer.id);
                                  setLocalError(null);
                                  try {
                                    await onConnectPeer(peer);
                                  } catch (err) {
                                    setLocalError(
                                      err instanceof Error
                                        ? err.message
                                        : `Unable to connect to ${displayTitle}`,
                                    );
                                  } finally {
                                    setConnectingPeerId(null);
                                  }
                                }}
                                className={
                                  isOwnDevice && onDirectRemotePeer
                                    ? 'ta-control-shadow inline-flex h-7 items-center gap-1.5 rounded-md border border-line-strong bg-surface px-2.5 text-xs font-medium text-ink transition hover:bg-surface-hover disabled:opacity-50'
                                    : 'ta-primary-shadow inline-flex h-7 items-center gap-1.5 rounded-md bg-accent px-3 text-xs font-medium text-accent-ink transition hover:bg-accent-hover disabled:opacity-50'
                                }
                              >
                                <Video className="h-3 w-3" />
                                {connectingPeerId === peer.id
                                  ? 'Joining…'
                                  : isOwnDevice
                                    ? 'Meet'
                                    : 'Join'}
                              </button>
                            </div>
                          ) : (
                            <span className="text-xs text-ink-3">
                              {isSelf
                                ? 'This computer'
                                : !isControllable
                                  ? 'TailAssist not active'
                                  : 'Ready'}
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

      {savedTailcatHosts.length > 0 && agentReady && onConnectTailcat && (
        <section className="border-t border-line px-6 py-4">
          <div className="mb-2.5 flex items-baseline justify-between gap-2">
            <h2 className="text-[13px] font-semibold text-ink">Saved P2P Computers (Tailcat)</h2>
            <span className="font-mono text-[11px] text-ink-3">
              {savedTailcatHosts.length} saved · 1-click reconnect
            </span>
          </div>
          <div className="divide-y divide-line rounded-lg border border-line bg-rail">
            {savedTailcatHosts.map((item) => (
              <div
                key={item.address}
                className="flex flex-wrap items-center justify-between gap-3 px-3.5 py-2.5 text-xs"
              >
                <div className="flex min-w-0 items-center gap-2.5">
                  <span className="inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-md border border-line bg-surface text-ink-2">
                    <PeerOsIcon os={item.hostOS} />
                  </span>
                  <div className="min-w-0">
                    <div className="flex items-center gap-1.5">
                      <span className="truncate font-medium text-ink">{item.label}</span>
                      {item.unattended && (
                        <span className="rounded border border-accent-border/60 bg-accent-soft px-1.5 py-0.5 text-[10px] font-medium text-accent-text">
                          Unattended
                        </span>
                      )}
                    </div>
                    <p className="truncate font-mono text-[11px] text-ink-3">
                      {item.address.slice(0, 22)}…
                    </p>
                  </div>
                </div>
                <div className="flex items-center gap-1.5">
                  <button
                    type="button"
                    disabled={connectingSavedAddr === item.address}
                    onClick={async () => {
                      setConnectingSavedAddr(item.address);
                      setLocalError(null);
                      try {
                        await onConnectTailcat(item.address, { label: item.label });
                      } catch (err) {
                        setLocalError(
                          err instanceof Error
                            ? err.message
                            : `Unable to reconnect to ${item.label}`,
                        );
                      } finally {
                        setConnectingSavedAddr(null);
                      }
                    }}
                    className="ta-primary-shadow inline-flex h-7 items-center gap-1.5 rounded-md bg-accent px-2.5 text-xs font-medium text-accent-ink transition hover:bg-accent-hover disabled:opacity-50"
                  >
                    <MousePointer2 className="h-3 w-3" />
                    {connectingSavedAddr === item.address
                      ? 'Connecting…'
                      : item.unattended
                        ? 'Remote Access'
                        : 'Connect'}
                  </button>
                  {onRemoveSavedTailcat && (
                    <button
                      type="button"
                      title="Remove saved computer"
                      aria-label={`Remove ${item.label}`}
                      onClick={() => onRemoveSavedTailcat(item.address)}
                      className="inline-flex h-7 w-7 items-center justify-center rounded-md text-ink-3 transition hover:bg-danger-soft hover:text-danger-text"
                    >
                      <Trash2 className="h-3.5 w-3.5" />
                    </button>
                  )}
                </div>
              </div>
            ))}
          </div>
        </section>
      )}

      <NetworkToolsPanel onConnectTailcat={onConnectTailcat} />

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
