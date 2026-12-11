import type {
  AudioModelPackStatus,
  AuditLogEntry,
  CaptureStatusResponse,
  HealthResponse,
  PeerTrustEntry,
  PreferredVideoCodec,
  SystemReadinessResponse,
  TailnetStatusResponse,
  TelemetryStatus,
  UpdateCheckResponse,
} from '@tailassist/protocol';
import {
  CheckCircle2,
  Download,
  Globe,
  Lock,
  RefreshCw,
  Shield,
  ShieldAlert,
  Terminal,
  Trash2,
  UserCheck,
} from 'lucide-react';
import { useCallback, useEffect, useMemo, useState } from 'react';
import { DisplayManagerPanel } from '../../components/capture/DisplayManagerPanel';
import { HostServicesPanel } from '../../components/capture/HostServicesPanel';
import { UpdateInstallerPanel } from '../../components/capture/UpdateInstallerPanel';
import { DirectNetworkSection } from '../../components/network/DirectNetworkSection';
import { TailcatSection } from '../../components/network/TailcatSection';
import { ThemeSwitcher } from '../../components/ThemeSwitcher';
import { DeviceInvitesPanel } from '../../components/tailnet/DeviceInvitesPanel';
import { api } from '../../lib/api';
import { useHostI18n } from '../../lib/i18n';
import {
  type DynamicRangeMode,
  loadRemoteControlPrefs,
  type RemoteControlPrefs,
  saveDynamicRangePref,
  saveMapCrossOSModifiersPref,
  saveNativeResolutionPref,
  savePreferredCodecPref,
  saveShowHostCursorPref,
  subscribeRemoteControlPrefs,
} from '../../lib/remotePrefs';
import { resolveApiPath } from '../../lib/remoteTarget';
import { detectViewerVideoCapabilities } from '../../lib/sdp';

interface SettingsPanelProps {
  health: HealthResponse | null;
  tailnetStatus?: TailnetStatusResponse | null;
  auditLogs?: AuditLogEntry[];
  onRefreshHost?: () => Promise<void>;
}

type SettingsTab = 'readiness' | 'network' | 'privacy' | 'updates';
type PayloadTab = 'heartbeat' | 'session_end';

const SETTINGS_TABS: Array<{ id: SettingsTab; label: string; icon: typeof CheckCircle2 }> = [
  { id: 'readiness', label: 'Host Readiness', icon: CheckCircle2 },
  { id: 'network', label: 'Tailnet & Funnel', icon: Globe },
  { id: 'privacy', label: 'Telemetry & Audit', icon: Shield },
  { id: 'updates', label: 'Updates', icon: Download },
];

const PRIVACY_GUARANTEES = [
  'Zero PII collected: no IPs, emails, tailnet names, hostnames, room tokens, clipboard contents, or filenames.',
  'Rotating monthly install hash derived via SHA-256(local_0600_seed + ":" + YYYY-MM) with no cross-month tracking.',
  'Locally throttled to at most 1 heartbeat per UTC day so app restarts never double-send.',
  'Unconditionally honors DO_NOT_TRACK=1, TAILASSIST_NO_TELEMETRY=1, and --no-telemetry.',
  'Short async HTTP timeout (3s) with silent offline failure — never blocks startup or exit.',
];

export function SettingsPanel({
  health,
  tailnetStatus = null,
  auditLogs = [],
  onRefreshHost,
}: SettingsPanelProps) {
  const { t } = useHostI18n();
  const [activeTab, setActiveTab] = useState<SettingsTab>('readiness');
  const [status, setStatus] = useState<TelemetryStatus | null>(null);
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [funnelBusy, setFunnelBusy] = useState(false);
  const [readiness, setReadiness] = useState<SystemReadinessResponse | null>(null);
  const [readinessLoading, setReadinessLoading] = useState(false);
  const [captureStatus, setCaptureStatus] = useState<CaptureStatusResponse | null>(null);
  const [updateInfo, setUpdateInfo] = useState<UpdateCheckResponse | null>(null);
  const [checkingUpdate, setCheckingUpdate] = useState(false);
  const [df3Status, setDf3Status] = useState<AudioModelPackStatus | null>(null);
  const [df3Busy, setDf3Busy] = useState(false);
  const [storedPeers, setStoredPeers] = useState<PeerTrustEntry[]>([]);
  const [peerBusyId, setPeerBusyId] = useState<string | null>(null);
  const [newPeerLogin, setNewPeerLogin] = useState('');
  const [newPeerName, setNewPeerName] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [payloadTab, setPayloadTab] = useState<PayloadTab>('heartbeat');
  const [remotePrefs, setRemotePrefs] = useState<RemoteControlPrefs>(() =>
    loadRemoteControlPrefs(),
  );
  const viewerVideoCaps = useMemo(() => detectViewerVideoCapabilities(), []);

  useEffect(() => subscribeRemoteControlPrefs(setRemotePrefs), []);

  const loadSettings = useCallback(async () => {
    setLoading(true);
    try {
      const next = await api.getTelemetrySettings();
      setStatus(next);
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to load telemetry settings');
    } finally {
      setLoading(false);
    }
  }, []);

  const loadReadiness = useCallback(async () => {
    setReadinessLoading(true);
    try {
      const [next, cap] = await Promise.all([
        api.getSystemReadiness(),
        api.getCaptureStatus().catch(() => null),
      ]);
      setReadiness(next);
      if (cap) setCaptureStatus(cap);
    } catch {
      // Non-fatal: Settings still renders telemetry and tailnet controls.
    } finally {
      setReadinessLoading(false);
    }
  }, []);

  const loadDf3 = useCallback(async () => {
    try {
      setDf3Status(await api.getDeepFilterNet3Status());
    } catch {
      // Optional model pack endpoint may not be configured.
    }
  }, []);

  const loadTrustedPeers = useCallback(async () => {
    try {
      const res = await api.listTrustedPeers();
      setStoredPeers(res.peers ?? []);
    } catch {
      // ignore if storage unavailable
    }
  }, []);

  useEffect(() => {
    void loadSettings();
    void loadReadiness();
    void loadDf3();
    void loadTrustedPeers();
  }, [loadSettings, loadReadiness, loadDf3, loadTrustedPeers]);

  const handleAddTrustedPeer = async (e: React.FormEvent) => {
    e.preventDefault();
    const login = newPeerLogin.trim();
    if (!login || peerBusyId === '__new') return;
    setPeerBusyId('__new');
    setError(null);
    try {
      await api.upsertTrustedPeer({
        tailnet_login: login,
        display_name: newPeerName.trim() || login,
        trusted: true,
        allow_input_default: false,
      });
      setNewPeerLogin('');
      setNewPeerName('');
      await loadTrustedPeers();
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to save trusted peer');
    } finally {
      setPeerBusyId(null);
    }
  };

  const handlePatchPeerTrust = async (
    peer: PeerTrustEntry,
    patch: { trusted?: boolean; allow_input_default?: boolean },
  ) => {
    setPeerBusyId(peer.id);
    setError(null);
    try {
      const updated = await api.updatePeerTrust(peer.id, patch);
      setStoredPeers((prev) => prev.map((p) => (p.id === peer.id ? updated : p)));
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to update peer trust');
    } finally {
      setPeerBusyId(null);
    }
  };

  const handleDeleteTrustedPeer = async (peerId: string) => {
    setPeerBusyId(peerId);
    setError(null);
    try {
      await api.deleteTrustedPeer(peerId);
      setStoredPeers((prev) => prev.filter((p) => p.id !== peerId));
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to remove peer');
    } finally {
      setPeerBusyId(null);
    }
  };

  useEffect(() => {
    if (!df3Busy && !df3Status?.installing) return;
    const timer = window.setInterval(() => void loadDf3(), 600);
    return () => window.clearInterval(timer);
  }, [df3Busy, df3Status?.installing, loadDf3]);

  const handleInstallDf3 = async () => {
    if (df3Busy) return;
    setDf3Busy(true);
    setError(null);
    try {
      const next = await api.installDeepFilterNet3();
      setDf3Status(next);
      if (next.error) setError(next.error);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to install DeepFilterNet3 pack');
    } finally {
      setDf3Busy(false);
    }
  };

  const handleRemoveDf3 = async () => {
    if (df3Busy) return;
    setDf3Busy(true);
    setError(null);
    try {
      setDf3Status(await api.removeDeepFilterNet3());
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to remove DeepFilterNet3 pack');
    } finally {
      setDf3Busy(false);
    }
  };

  const handleToggle = async () => {
    if (!status || status.locked_by_env || saving) return;
    setSaving(true);
    setError(null);
    try {
      const updated = await api.updateTelemetrySettings({ enabled: !status.enabled });
      setStatus(updated);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to update telemetry preference');
    } finally {
      setSaving(false);
    }
  };

  const handleToggleFunnel = async () => {
    if (!tailnetStatus || funnelBusy) return;
    setFunnelBusy(true);
    setError(null);
    try {
      await api.setTailnetFunnel({ enabled: !tailnetStatus.funnel_active });
      await onRefreshHost?.();
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to toggle Guest Funnel');
    } finally {
      setFunnelBusy(false);
    }
  };

  const handleCheckUpdates = async () => {
    if (checkingUpdate) return;
    setCheckingUpdate(true);
    try {
      const res = await api.checkForUpdates(true);
      setUpdateInfo(res);
    } catch (err) {
      setUpdateInfo({
        current_version: health?.version ?? 'unknown',
        update_available: false,
        disabled: false,
        checked_at: new Date().toISOString(),
        error: err instanceof Error ? err.message : 'Update check failed',
      });
    } finally {
      setCheckingUpdate(false);
    }
  };

  const activePayload =
    payloadTab === 'heartbeat' ? status?.sample_heartbeat : status?.sample_session_end;

  return (
    <div className="flex flex-1 flex-col">
      {/* Settings Header + Prodular-style Hairline Tab Bar */}
      <header className="border-b border-line px-6 pt-4">
        <div className="flex flex-wrap items-center justify-between gap-3 pb-3.5">
          <div>
            <h1 className="text-[18px] font-semibold tracking-tight text-ink">Settings</h1>
            <p className="mt-0.5 text-[12.5px] text-ink-2">
              Host capability probes, Tailscale network routing, privacy controls, and verified
              releases.
            </p>
          </div>
          <ThemeSwitcher />
        </div>

        <nav
          className="-mb-px flex items-center gap-5 overflow-x-auto"
          aria-label="Settings sections"
        >
          {SETTINGS_TABS.map(({ id, label, icon: Icon }) => {
            const active = activeTab === id;
            return (
              <button
                key={id}
                type="button"
                onClick={() => setActiveTab(id)}
                className={`inline-flex shrink-0 items-center gap-2 border-b-2 pb-2.5 text-[12.5px] font-medium transition ${
                  active ? 'border-accent text-ink' : 'border-transparent text-ink-2 hover:text-ink'
                }`}
              >
                <Icon
                  className={`h-3.5 w-3.5 ${active ? 'text-accent-text' : 'text-ink-3'}`}
                  aria-hidden="true"
                />
                {label}
              </button>
            );
          })}
        </nav>
      </header>

      {error && (
        <div className="flex items-center gap-2 border-b border-line bg-danger-soft px-6 py-2.5 text-xs text-danger-text">
          <ShieldAlert className="h-3.5 w-3.5 shrink-0" />
          <span>{error}</span>
        </div>
      )}

      {/* Content Pane (clean hairline rhythm, zero nested card boxes) */}
      <div className="max-w-3xl flex-1 px-6 py-5">
        {/* TAB 1: HOST READINESS */}
        {activeTab === 'readiness' && (
          <section className="space-y-4">
            <DisplayManagerPanel />
            <HostServicesPanel />
            <div className="flex flex-wrap items-center justify-between gap-3">
              <div>
                <div className="flex items-center gap-2">
                  <h2 className="text-[14.5px] font-semibold text-ink">
                    Host Readiness &amp; Permissions
                  </h2>
                  {readiness && (
                    <span
                      className={`inline-flex items-center gap-1.5 font-mono text-[11px] ${
                        readiness.all_ready ? 'text-live-text' : 'text-warn-text'
                      }`}
                    >
                      <span
                        className={`h-1.5 w-1.5 rounded-full ${
                          readiness.all_ready ? 'bg-live' : 'bg-warn'
                        }`}
                      />
                      {readiness.all_ready ? 'All ready' : 'Attention needed'}
                    </span>
                  )}
                </div>
                <p className="mt-0.5 text-xs text-ink-2">
                  Live OS probes for capture, audio loopback, remote HID control, and clipboard
                  sync. Panic hotkey:{' '}
                  <span className="font-mono text-ink">
                    {readiness?.panic_hotkey ?? 'Ctrl+Alt+Shift+Backspace'}
                  </span>
                </p>
              </div>

              <button
                type="button"
                disabled={readinessLoading}
                onClick={() => void loadReadiness()}
                className="ta-control-shadow inline-flex h-7 items-center gap-1.5 rounded-md border border-line-strong bg-surface px-2.5 text-xs font-medium text-ink transition hover:bg-surface-hover disabled:opacity-50"
              >
                <RefreshCw className={`h-3 w-3 ${readinessLoading ? 'animate-spin' : ''}`} />
                Re-check
              </button>
            </div>

            {readiness && readiness.checks.length > 0 ? (
              <div className="divide-y divide-line">
                {readiness.checks.map((chk) => (
                  <div
                    key={chk.id}
                    className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-4 py-3"
                  >
                    <div className="min-w-0">
                      <div className="flex items-center gap-2 text-[13px] font-medium text-ink">
                        <span
                          className={`h-1.5 w-1.5 shrink-0 rounded-full ${
                            chk.ready ? 'bg-live' : chk.required ? 'bg-warn' : 'bg-ink-3'
                          }`}
                        />
                        {chk.title}
                      </div>
                      <p className="mt-0.5 pl-3.5 text-xs text-ink-2">{chk.detail}</p>
                      {chk.guidance && (
                        <div className="mt-1 flex flex-wrap items-center gap-2 pl-3.5">
                          <p className="text-[11.5px] text-warn-text">{chk.guidance}</p>
                          {(chk.id === 'remote_input' || chk.id === 'screen_capture') && (
                            <button
                              type="button"
                              onClick={() =>
                                void api
                                  .openSystemSettings(
                                    chk.id === 'remote_input'
                                      ? 'accessibility'
                                      : 'screen_recording',
                                  )
                                  .catch(() => {})
                              }
                              className="inline-flex h-6 items-center gap-1 rounded border border-warn/40 bg-warn-soft px-2 text-[10.5px] font-semibold text-warn-text transition hover:bg-warn/25"
                            >
                              {chk.id === 'remote_input'
                                ? 'Open Accessibility Settings'
                                : 'Open Screen Recording Settings'}
                            </button>
                          )}
                        </div>
                      )}
                    </div>
                    <span
                      className={`font-mono text-[11px] font-medium ${
                        chk.ready
                          ? 'text-live-text'
                          : chk.required
                            ? 'text-warn-text'
                            : 'text-ink-3'
                      }`}
                    >
                      {chk.ready ? 'Ready' : chk.required ? 'Action needed' : 'Optional'}
                    </span>
                  </div>
                ))}
              </div>
            ) : (
              <p className="py-6 text-xs text-ink-3">
                {readinessLoading ? 'Running host capability probes...' : 'No probes reported.'}
              </p>
            )}

            {/* Remote Control Cursor & Keyboard Preferences */}
            <div className="border-t border-line pt-5">
              <div>
                <h2 className="text-[14.5px] font-semibold text-ink">Remote Control Preferences</h2>
                <p className="mt-0.5 text-xs text-ink-2">
                  Configure pointer visibility and keyboard shortcut mapping while controlling
                  another computer.
                </p>
              </div>
              <div className="mt-3 divide-y divide-line">
                <div className="flex items-center justify-between gap-4 py-3">
                  <div className="min-w-0">
                    <p className="text-[13px] font-medium text-ink">
                      Show main machine cursor while controlling
                    </p>
                    <p className="mt-0.5 text-xs text-ink-2">
                      Hidden by default so you see one responsive dynamic cursor matching the remote
                      computer without double-cursor lag.
                    </p>
                  </div>
                  <button
                    type="button"
                    role="switch"
                    aria-checked={remotePrefs.showHostCursor}
                    aria-label="Show main machine cursor while controlling"
                    onClick={() => saveShowHostCursorPref(!remotePrefs.showHostCursor)}
                    className={`relative h-5 w-9 shrink-0 rounded-full border transition ${
                      remotePrefs.showHostCursor
                        ? 'border-accent bg-accent'
                        : 'border-line-strong bg-surface-hover'
                    }`}
                  >
                    <span
                      className={`block h-3.5 w-3.5 rounded-full bg-white shadow transition-transform ${
                        remotePrefs.showHostCursor ? 'translate-x-4' : 'translate-x-0.5'
                      }`}
                    />
                  </button>
                </div>

                <div className="flex items-center justify-between gap-4 py-3">
                  <div className="min-w-0">
                    <p className="text-[13px] font-medium text-ink">
                      Smart cross-OS shortcuts (Ctrl ↔ Cmd)
                    </p>
                    <p className="mt-0.5 text-xs text-ink-2">
                      Automatically maps Cmd on macOS to Ctrl on Linux/Windows (and Ctrl on
                      Linux/Windows to Cmd on macOS) so Copy, Paste, Select All, and Undo feel
                      native.
                    </p>
                  </div>
                  <button
                    type="button"
                    role="switch"
                    aria-checked={remotePrefs.mapCrossOSModifiers}
                    aria-label="Smart cross-OS shortcuts"
                    onClick={() => saveMapCrossOSModifiersPref(!remotePrefs.mapCrossOSModifiers)}
                    className={`relative h-5 w-9 shrink-0 rounded-full border transition ${
                      remotePrefs.mapCrossOSModifiers
                        ? 'border-accent bg-accent'
                        : 'border-line-strong bg-surface-hover'
                    }`}
                  >
                    <span
                      className={`block h-3.5 w-3.5 rounded-full bg-white shadow transition-transform ${
                        remotePrefs.mapCrossOSModifiers ? 'translate-x-4' : 'translate-x-0.5'
                      }`}
                    />
                  </button>
                </div>
              </div>
            </div>

            {/* Stream Quality, Codec & HDR Preferences */}
            <div className="border-t border-line pt-5">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div>
                  <h2 className="text-[14.5px] font-semibold text-ink">Stream Quality &amp; HDR</h2>
                  <p className="mt-0.5 text-xs text-ink-2">
                    Control native 2K/4K resolution, hardware H.265/HEVC negotiation, and 10-bit HDR
                    streaming with automatic SDR tone-mapping fallback.
                  </p>
                </div>
                <div className="flex items-center gap-1.5 font-mono text-[10.5px]">
                  <span
                    className={`rounded-full border px-2 py-0.5 ${
                      viewerVideoCaps.supportsHEVC
                        ? 'border-live/30 bg-live-soft text-live-text'
                        : 'border-line-strong bg-surface text-ink-3'
                    }`}
                  >
                    {viewerVideoCaps.supportsHEVC ? 'HEVC Ready' : 'H.264 High'}
                  </span>
                  <span
                    className={`rounded-full border px-2 py-0.5 ${
                      viewerVideoCaps.supportsDisplayHDR && viewerVideoCaps.supportsHEVCMain10
                        ? 'border-accent/40 bg-accent-soft text-accent-text'
                        : 'border-line-strong bg-surface text-ink-3'
                    }`}
                  >
                    {viewerVideoCaps.supportsDisplayHDR && viewerVideoCaps.supportsHEVCMain10
                      ? 'HDR10 Ready'
                      : 'SDR Display'}
                  </span>
                  {captureStatus && (
                    <span
                      className={`rounded-full border px-2 py-0.5 ${
                        captureStatus.hdr_supported
                          ? 'border-live/30 bg-live-soft text-live-text'
                          : 'border-line-strong bg-surface text-ink-3'
                      }`}
                    >
                      {captureStatus.hdr_supported
                        ? t('host.dynamicRangeHostSupported')
                        : t('host.dynamicRangeHostUnsupported')}
                    </span>
                  )}
                </div>
              </div>

              <div className="mt-3 divide-y divide-line">
                <div className="flex items-center justify-between gap-4 py-3">
                  <div className="min-w-0">
                    <p className="text-[13px] font-medium text-ink">
                      Native display resolution (up to 4K / Ultrawide)
                    </p>
                    <p className="mt-0.5 text-xs text-ink-2">
                      Streams at the remote screen&apos;s full native pixels (up to 3840×2160) in
                      High and Ultra modes for razor-sharp code and UI text. Turn off to cap at
                      1080p.
                    </p>
                  </div>
                  <button
                    type="button"
                    role="switch"
                    aria-checked={remotePrefs.nativeResolution}
                    aria-label="Native display resolution"
                    onClick={() => saveNativeResolutionPref(!remotePrefs.nativeResolution)}
                    className={`relative h-5 w-9 shrink-0 rounded-full border transition ${
                      remotePrefs.nativeResolution
                        ? 'border-accent bg-accent'
                        : 'border-line-strong bg-surface-hover'
                    }`}
                  >
                    <span
                      className={`block h-3.5 w-3.5 rounded-full bg-white shadow transition-transform ${
                        remotePrefs.nativeResolution ? 'translate-x-4' : 'translate-x-0.5'
                      }`}
                    />
                  </button>
                </div>

                <div className="flex items-center justify-between gap-4 py-3">
                  <div className="min-w-0">
                    <p className="text-[13px] font-medium text-ink">Video codec preference</p>
                    <p className="mt-0.5 text-xs text-ink-2">
                      Auto prefers hardware H.265/HEVC (~40% sharper detail per Mbps) when both
                      machines support it, falling back smoothly to H.264 High Profile (BT.709).
                    </p>
                  </div>
                  <select
                    aria-label="Video codec preference"
                    value={remotePrefs.preferredCodec}
                    onChange={(e) => savePreferredCodecPref(e.target.value as PreferredVideoCodec)}
                    className="h-7 shrink-0 rounded-md border border-line-strong bg-surface px-2 text-xs font-medium text-ink focus:border-accent focus:outline-none"
                  >
                    <option value="auto">Auto (HEVC / H.264 High)</option>
                    <option value="h265">H.265 / HEVC</option>
                    <option value="h264">H.264 High</option>
                  </select>
                </div>

                <div className="space-y-2 py-3">
                  <div className="flex flex-wrap items-center justify-between gap-4">
                    <div className="min-w-0 flex-1">
                      <p className="text-[13px] font-medium text-ink">{t('host.dynamicRange')}</p>
                      <p className="mt-0.5 text-xs text-ink-2">
                        {t('host.dynamicRangeDescription')}
                      </p>
                    </div>
                    <fieldset
                      aria-label={t('host.dynamicRange')}
                      className="inline-flex shrink-0 rounded-md border border-line-strong bg-inset p-0.5 text-xs"
                    >
                      {(
                        [
                          { id: 'sdr', label: t('host.dynamicRangeSdr') },
                          { id: 'auto', label: t('host.dynamicRangeAuto') },
                          { id: 'hdr', label: t('host.dynamicRangeHdr') },
                        ] as Array<{ id: DynamicRangeMode; label: string }>
                      ).map((opt) => {
                        const selected = remotePrefs.dynamicRange === opt.id;
                        return (
                          <button
                            key={opt.id}
                            type="button"
                            aria-pressed={selected}
                            onClick={() => saveDynamicRangePref(opt.id)}
                            className={`h-6 rounded-[4px] px-2.5 font-medium transition ${
                              selected ? 'bg-surface-active text-ink' : 'text-ink-2 hover:text-ink'
                            }`}
                          >
                            {opt.label}
                          </button>
                        );
                      })}
                    </fieldset>
                  </div>
                  <p className="text-[11.5px] leading-relaxed text-ink-3">
                    {t('host.dynamicRangeFallbackNote')}{' '}
                    {captureStatus
                      ? captureStatus.hdr_supported
                        ? `(${t('host.dynamicRangeHostSupported')}.)`
                        : `(${t('host.dynamicRangeHostUnsupported')}.)`
                      : null}
                  </p>
                </div>
              </div>
            </div>
          </section>
        )}

        {/* TAB 2: TAILNET & FUNNEL */}
        {activeTab === 'network' && (
          <div className="space-y-6">
            <section className="space-y-3">
              <div>
                <h2 className="text-[14.5px] font-semibold text-ink">Tailnet &amp; Guest Funnel</h2>
                <p className="mt-0.5 text-xs text-ink-2">
                  Route private sessions over WireGuard or publish time-boxed guest links over
                  Tailscale Funnel without opening router ports.
                </p>
              </div>

              {tailnetStatus ? (
                <div className="divide-y divide-line">
                  <div className="flex items-center justify-between gap-4 py-3">
                    <div className="min-w-0">
                      <p className="text-[13px] font-medium text-ink">MagicDNS Hostname</p>
                      <p className="mt-0.5 truncate font-mono text-xs text-ink-2">
                        {tailnetStatus.magic_dns_name || tailnetStatus.hostname || '—'}
                      </p>
                    </div>
                    <span className="font-mono text-[11px] text-ink-2">
                      {tailnetStatus.capabilities?.magic_dns_enabled
                        ? 'MagicDNS OK'
                        : 'MagicDNS Off'}{' '}
                      · {tailnetStatus.capabilities?.https_enabled ? 'HTTPS OK' : 'HTTPS Off'}
                    </span>
                  </div>

                  <div className="flex items-center justify-between gap-4 py-3">
                    <div>
                      <p className="text-[13px] font-medium text-ink">Public Guest Funnel</p>
                      <p className="mt-0.5 text-xs text-ink-2">
                        {tailnetStatus.capabilities?.funnel_capable
                          ? 'Allows zero-install browser guests using a 6-digit PIN + host approval.'
                          : 'Funnel ACL is not granted on this tailnet node yet.'}
                      </p>
                    </div>
                    {tailnetStatus.mode === 'tailnet' && tailnetStatus.ready ? (
                      <button
                        type="button"
                        role="switch"
                        aria-checked={tailnetStatus.funnel_active}
                        aria-label="Toggle Public Guest Funnel"
                        disabled={
                          funnelBusy ||
                          (!tailnetStatus.funnel_active &&
                            !tailnetStatus.capabilities?.funnel_capable)
                        }
                        onClick={() => void handleToggleFunnel()}
                        className={`relative h-5 w-9 shrink-0 rounded-full border transition disabled:cursor-not-allowed disabled:opacity-45 ${
                          tailnetStatus.funnel_active
                            ? 'border-accent bg-accent'
                            : 'border-line-strong bg-surface-active'
                        }`}
                      >
                        <span
                          className={`block h-3.5 w-3.5 rounded-full bg-white transition-transform ${
                            tailnetStatus.funnel_active ? 'translate-x-4' : 'translate-x-0.5'
                          }`}
                        />
                      </button>
                    ) : (
                      <span className="font-mono text-[11px] text-ink-3">Local mode</span>
                    )}
                  </div>

                  <div className="flex items-center justify-between gap-4 py-3">
                    <div>
                      <p className="text-[13px] font-medium text-ink">Tailscale IP</p>
                      <p className="mt-0.5 font-mono text-xs text-ink-2">
                        {tailnetStatus.tailnet_ips?.join(', ') || tailnetStatus.mode}
                      </p>
                    </div>
                    <span className="font-mono text-[11px] text-ink-3">WireGuard</span>
                  </div>

                  <div className="flex items-center justify-between gap-4 py-3">
                    <div>
                      <p className="text-[13px] font-medium text-ink">DNS-Bypass Loopback Proxy</p>
                      <p className="mt-0.5 text-xs text-ink-2">
                        Fallback listener for browsers that override private DNS resolution.
                      </p>
                    </div>
                    <span className="font-mono text-[11px] text-ink-2">
                      {tailnetStatus.loopback_proxy_addr || 'Inactive'}
                    </span>
                  </div>
                </div>
              ) : (
                <p className="py-4 text-xs text-ink-3">Tailnet status unavailable.</p>
              )}
            </section>

            <DirectNetworkSection />

            <TailcatSection />

            <DeviceInvitesPanel />
          </div>
        )}

        {/* TAB 3: TELEMETRY & AUDIT */}
        {activeTab === 'privacy' && (
          <div className="space-y-6">
            <section className="space-y-4">
              <div className="flex flex-wrap items-center justify-between gap-3">
                <div>
                  <h2 className="text-[14.5px] font-semibold text-ink">Anonymous Telemetry</h2>
                  <p className="mt-0.5 text-xs text-ink-2">
                    Measures OS breakdown and Direct WebRTC P2P rates with zero personal data.
                  </p>
                </div>
                <button
                  type="button"
                  onClick={() => void loadSettings()}
                  disabled={loading}
                  className="ta-control-shadow inline-flex h-7 items-center gap-1.5 rounded-md border border-line-strong bg-surface px-2.5 text-xs font-medium text-ink transition hover:bg-surface-hover disabled:opacity-50"
                >
                  <RefreshCw className={`h-3 w-3 ${loading ? 'animate-spin' : ''}`} />
                  Refresh
                </button>
              </div>

              <div className="flex items-center justify-between gap-4 border-y border-line py-3">
                <div>
                  <p className="text-[13px] font-medium text-ink">
                    Share daily heartbeat &amp; coarse transport counters
                  </p>
                  <p className="mt-0.5 text-xs text-ink-2">
                    {status?.locked_by_env
                      ? `Locked off by ${status.lock_reason}=1 in the host environment.`
                      : status?.enabled
                        ? 'Enabled. Sends at most 1 heartbeat/day and coarse session buckets.'
                        : 'Disabled. Zero telemetry events leave this host.'}
                  </p>
                </div>
                <button
                  type="button"
                  role="switch"
                  aria-checked={status?.enabled ?? false}
                  aria-label="Toggle anonymous telemetry"
                  disabled={loading || saving || !status || status.locked_by_env}
                  onClick={() => void handleToggle()}
                  className={`relative h-5 w-9 shrink-0 rounded-full border transition disabled:cursor-not-allowed disabled:opacity-45 ${
                    status?.enabled
                      ? 'border-accent bg-accent'
                      : 'border-line-strong bg-surface-active'
                  }`}
                >
                  <span
                    className={`block h-3.5 w-3.5 rounded-full bg-white transition-transform ${
                      status?.enabled ? 'translate-x-4' : 'translate-x-0.5'
                    }`}
                  />
                </button>
              </div>

              {status?.locked_by_env && (
                <div className="flex items-center gap-2 rounded-md bg-warn-soft px-3 py-2 text-xs text-warn-text">
                  <Lock className="h-3.5 w-3.5 shrink-0" />
                  <span>
                    <span className="font-mono">{status.lock_reason}</span> is set — TailAssist
                    keeps telemetry unconditionally disabled.
                  </span>
                </div>
              )}

              {health?.mode === 'dev-local' && (
                <div className="flex items-center gap-2 rounded-md bg-accent-soft px-3 py-2 text-xs text-accent-text">
                  <Terminal className="h-3.5 w-3.5 shrink-0" />
                  <span>
                    Running in <span className="font-mono">--dev-local</span> mode: defaults to{' '}
                    <span className="font-mono">noop</span> reporter unless{' '}
                    <span className="font-mono">TAILASSIST_TELEMETRY_ENDPOINT</span> is set.
                  </span>
                </div>
              )}

              {/* Metadata Hairline Grid */}
              <dl className="divide-y divide-line text-xs">
                <div className="flex items-center justify-between gap-4 py-2">
                  <dt className="text-ink-2">Collector backend</dt>
                  <dd className="font-mono text-ink">
                    {status?.backend ?? '—'}
                    {status?.endpoint ? ` (${status.endpoint})` : ''}
                  </dd>
                </div>
                <div className="flex items-center justify-between gap-4 py-2">
                  <dt className="text-ink-2">Rotating monthly hash</dt>
                  <dd className="font-mono text-ink">
                    {status?.install_hash_preview || '—'}{' '}
                    {status?.current_month ? `· ${status.current_month}` : ''}
                  </dd>
                </div>
                <div className="flex items-center justify-between gap-4 py-2">
                  <dt className="text-ink-2">Last daily heartbeat</dt>
                  <dd className="font-mono text-ink">
                    {status?.last_heartbeat_day || 'Not sent yet'}
                  </dd>
                </div>
                <div className="flex items-center justify-between gap-4 py-2">
                  <dt className="text-ink-2">Persistence file mode</dt>
                  <dd className="font-mono text-live-text">0600 (owner-only)</dd>
                </div>
              </dl>

              {/* Exact Wire Payload Inspector */}
              <div className="space-y-2.5 pt-2">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <h3 className="text-[13px] font-semibold text-ink">Exact Wire Payload</h3>
                  <div className="inline-flex rounded-md border border-line bg-inset p-0.5 text-[11px]">
                    <button
                      type="button"
                      onClick={() => setPayloadTab('heartbeat')}
                      className={`h-6 rounded-[4px] px-2.5 font-medium transition ${
                        payloadTab === 'heartbeat'
                          ? 'bg-surface-active text-ink'
                          : 'text-ink-2 hover:text-ink'
                      }`}
                    >
                      Daily Heartbeat
                    </button>
                    <button
                      type="button"
                      onClick={() => setPayloadTab('session_end')}
                      className={`h-6 rounded-[4px] px-2.5 font-medium transition ${
                        payloadTab === 'session_end'
                          ? 'bg-surface-active text-ink'
                          : 'text-ink-2 hover:text-ink'
                      }`}
                    >
                      Session End
                    </button>
                  </div>
                </div>
                <pre className="overflow-x-auto rounded-md border border-line bg-inset p-3.5 font-mono text-[11.5px] leading-relaxed text-ink-2">
                  {activePayload ? JSON.stringify(activePayload, null, 2) : 'Loading payload...'}
                </pre>
              </div>

              {/* Privacy Guardrails */}
              <div className="space-y-2 border-t border-line pt-4">
                <h3 className="text-[13px] font-semibold text-ink">Privacy Guarantees</h3>
                <ul className="space-y-1.5 text-xs leading-relaxed text-ink-2">
                  {PRIVACY_GUARANTEES.map((item) => (
                    <li key={item} className="flex items-start gap-2">
                      <span className="mt-1.5 h-1.5 w-1.5 shrink-0 rounded-full bg-live" />
                      <span>{item}</span>
                    </li>
                  ))}
                </ul>
              </div>
            </section>

            {/* Trusted Tailnet Peers (Unattended Own-Device Auto-Approve) */}
            <section className="space-y-3 border-t border-line pt-5">
              <div className="flex flex-wrap items-baseline justify-between gap-2">
                <div>
                  <h3 className="text-[13.5px] font-semibold text-ink">Trusted Tailnet Peers</h3>
                  <p className="mt-0.5 text-xs text-ink-2">
                    WhoIs-verified Tailscale accounts marked trusted bypass the manual knock gate on
                    private tailnet rooms. Public Funnel guests are never auto-approved.
                  </p>
                </div>
                <span className="font-mono text-[11px] text-ink-3">
                  {storedPeers.filter((p) => p.trusted).length} trusted
                </span>
              </div>

              <form onSubmit={(e) => void handleAddTrustedPeer(e)} className="flex flex-wrap gap-2">
                <input
                  type="text"
                  value={newPeerLogin}
                  onChange={(e) => setNewPeerLogin(e.target.value)}
                  placeholder="Tailscale login (e.g. you@example.com)"
                  className="h-8 min-w-[200px] flex-1 rounded-md border border-line-strong bg-inset px-2.5 text-xs text-ink placeholder:text-ink-3 focus:border-accent focus:outline-none"
                />
                <input
                  type="text"
                  value={newPeerName}
                  onChange={(e) => setNewPeerName(e.target.value)}
                  placeholder="Label (optional)"
                  className="h-8 w-36 rounded-md border border-line-strong bg-inset px-2.5 text-xs text-ink placeholder:text-ink-3 focus:border-accent focus:outline-none"
                />
                <button
                  type="submit"
                  disabled={!newPeerLogin.trim() || peerBusyId === '__new'}
                  className="ta-control-shadow inline-flex h-8 items-center gap-1.5 rounded-md border border-line-strong bg-surface px-3 text-xs font-medium text-ink transition hover:bg-surface-hover disabled:opacity-45"
                >
                  <UserCheck className="h-3.5 w-3.5 text-accent-text" />
                  Trust Peer
                </button>
              </form>

              {storedPeers.length === 0 ? (
                <p className="py-2 text-xs text-ink-3">
                  No saved peers yet. Add a Tailscale login above or approve a tailnet peer in a
                  session.
                </p>
              ) : (
                <div className="divide-y divide-line border-y border-line text-xs">
                  {storedPeers.map((peer) => {
                    const hasLogin = Boolean(peer.tailnet_login?.trim());
                    const busy = peerBusyId === peer.id;
                    return (
                      <div
                        key={peer.id}
                        className="flex flex-wrap items-center justify-between gap-3 py-2.5"
                      >
                        <div className="min-w-0">
                          <p className="truncate font-medium text-ink">{peer.display_name}</p>
                          <p className="truncate font-mono text-[11px] text-ink-3">
                            {hasLogin
                              ? peer.tailnet_login
                              : 'Anonymous guest · manual approval only'}
                          </p>
                        </div>

                        <div className="flex items-center gap-3">
                          <label className="inline-flex items-center gap-1.5 text-[11px] text-ink-2">
                            <input
                              type="checkbox"
                              checked={peer.trusted}
                              disabled={!hasLogin || busy}
                              onChange={(e) =>
                                void handlePatchPeerTrust(peer, { trusted: e.target.checked })
                              }
                              className="h-3.5 w-3.5 accent-accent"
                            />
                            Auto-approve
                          </label>

                          <label className="inline-flex items-center gap-1.5 text-[11px] text-ink-2">
                            <input
                              type="checkbox"
                              checked={peer.allow_input_default}
                              disabled={!peer.trusted || !hasLogin || busy}
                              onChange={(e) =>
                                void handlePatchPeerTrust(peer, {
                                  allow_input_default: e.target.checked,
                                })
                              }
                              className="h-3.5 w-3.5 accent-accent"
                            />
                            Auto-control
                          </label>

                          <button
                            type="button"
                            aria-label={`Remove ${peer.display_name}`}
                            disabled={busy}
                            onClick={() => void handleDeleteTrustedPeer(peer.id)}
                            className="rounded p-1 text-ink-3 transition hover:bg-danger-soft hover:text-danger-text disabled:opacity-45"
                          >
                            <Trash2 className="h-3.5 w-3.5" />
                          </button>
                        </div>
                      </div>
                    );
                  })}
                </div>
              )}
            </section>

            {/* Security Audit Log */}
            <section className="space-y-2.5 border-t border-line pt-5">
              <div className="flex items-baseline justify-between">
                <h3 className="text-[13.5px] font-semibold text-ink">Security Audit Log</h3>
                <span className="font-mono text-[11px] text-ink-3">
                  {auditLogs.length} events · SQLite
                </span>
              </div>
              {auditLogs.length === 0 ? (
                <p className="py-3 text-xs text-ink-3">No audit events recorded yet.</p>
              ) : (
                <div className="max-h-60 divide-y divide-line overflow-y-auto border-y border-line text-xs">
                  {auditLogs.map((entry) => (
                    <div key={entry.id} className="flex items-center justify-between gap-3 py-2">
                      <span className="font-mono text-accent-text">{entry.action}</span>
                      <span className="truncate text-ink-2">{entry.actor_id}</span>
                      <span className="shrink-0 font-mono text-[11px] text-ink-3">
                        {new Date(entry.created_at).toLocaleTimeString()}
                      </span>
                    </div>
                  ))}
                </div>
              )}
            </section>
          </div>
        )}

        {/* TAB 4: VERSION & UPDATES */}
        {activeTab === 'updates' && (
          <section className="space-y-4">
            <div className="flex flex-wrap items-center justify-between gap-3">
              <div>
                <h2 className="text-[14.5px] font-semibold text-ink">Version &amp; Updates</h2>
                <p className="mt-0.5 text-xs text-ink-2">
                  Signed releases verified against SHA-256 manifest checksums before downloading.
                </p>
              </div>
              <button
                type="button"
                disabled={checkingUpdate}
                onClick={() => void handleCheckUpdates()}
                className="ta-control-shadow inline-flex h-7 items-center gap-1.5 rounded-md border border-line-strong bg-surface px-3 text-xs font-medium text-ink transition hover:bg-surface-hover disabled:opacity-50"
              >
                <RefreshCw className={`h-3 w-3 ${checkingUpdate ? 'animate-spin' : ''}`} />
                {checkingUpdate ? 'Checking...' : 'Check for Updates'}
              </button>
            </div>

            <div className="divide-y divide-line">
              <div className="flex items-center justify-between py-3 text-xs">
                <div>
                  <p className="text-[13px] font-medium text-ink">Installed Build</p>
                  <p className="mt-0.5 font-mono text-ink-2">
                    TailAssist {health?.version ?? '0.1.0-dev'} · {health?.host_os ?? 'host'}
                  </p>
                </div>
                <span className="inline-flex items-center gap-1.5 text-ink-2">
                  <span className="h-1.5 w-1.5 rounded-full bg-live" />
                  Active
                </span>
              </div>

              {updateInfo && (
                <div className="py-3 text-xs">
                  {updateInfo.disabled ? (
                    <p className="text-ink-2">
                      Update checks are disabled by host environment (
                      <span className="font-mono">TAILASSIST_NO_UPDATE_CHECK=1</span>).
                    </p>
                  ) : updateInfo.error ? (
                    <p className="text-warn-text">{updateInfo.error}</p>
                  ) : updateInfo.update_available ? (
                    <div className="flex flex-wrap items-center justify-between gap-3">
                      <div className="space-y-0.5">
                        <p className="font-semibold text-live-text">
                          Update available: {updateInfo.latest_version}
                        </p>
                        {updateInfo.artifact_name && (
                          <p className="font-mono text-[11px] text-ink-2">
                            {updateInfo.artifact_name}
                            {updateInfo.artifact_sha256
                              ? ` · sha256:${updateInfo.artifact_sha256.slice(0, 12)}…`
                              : ''}
                          </p>
                        )}
                      </div>
                      {updateInfo.download_url && (
                        <a
                          href={resolveApiPath('/api/system/update/download')}
                          target="_blank"
                          rel="noreferrer"
                          className="ta-primary-shadow inline-flex h-7 items-center gap-1.5 rounded-md bg-accent px-3 text-xs font-medium text-accent-ink hover:bg-accent-hover"
                        >
                          <Download className="h-3.5 w-3.5" />
                          {t('host.downloadVerified')}
                        </a>
                      )}
                      {updateInfo.latest_version && (
                        <UpdateInstallerPanel version={updateInfo.latest_version} />
                      )}
                    </div>
                  ) : (
                    <p className="inline-flex items-center gap-1.5 text-live-text">
                      <span className="h-1.5 w-1.5 rounded-full bg-live" />
                      Up to date ({updateInfo.latest_version ?? updateInfo.current_version}).
                    </p>
                  )}
                </div>
              )}

              {/* Optional On-Demand DeepFilterNet3 Ultra Model Pack */}
              {df3Status && (
                <div className="space-y-2 py-3.5 text-xs">
                  <div className="flex flex-wrap items-center justify-between gap-3">
                    <div>
                      <p className="text-[13px] font-medium text-ink">
                        DeepFilterNet3 Ultra Voice Pack
                      </p>
                      <p className="mt-0.5 text-ink-2">
                        Optional local 48 kHz Krisp-grade noise suppressor served from this host to
                        all guests · <span className="font-mono">{df3Status.license}</span> ·{' '}
                        <span className="font-mono">
                          {(df3Status.total_bytes / (1024 * 1024)).toFixed(1)} MB
                        </span>
                      </p>
                    </div>

                    <div className="flex items-center gap-2">
                      {df3Status.installed ? (
                        <>
                          <span className="inline-flex items-center gap-1.5 font-mono text-[11px] text-live-text">
                            <span className="h-1.5 w-1.5 rounded-full bg-live" />
                            Installed
                          </span>
                          <button
                            type="button"
                            disabled={df3Busy}
                            onClick={() => void handleRemoveDf3()}
                            className="h-7 rounded-md px-2.5 text-xs font-medium text-danger-text transition hover:bg-danger-soft disabled:opacity-50"
                          >
                            Remove
                          </button>
                        </>
                      ) : (
                        <button
                          type="button"
                          disabled={df3Busy || df3Status.installing}
                          onClick={() => void handleInstallDf3()}
                          className="ta-control-shadow inline-flex h-7 items-center gap-1.5 rounded-md border border-line-strong bg-surface px-3 text-xs font-medium text-ink transition hover:bg-surface-hover disabled:opacity-50"
                        >
                          <Download className="h-3 w-3 text-accent-text" />
                          {df3Busy || df3Status.installing
                            ? `Installing ${
                                df3Status.total_bytes > 0
                                  ? Math.min(
                                      100,
                                      Math.round(
                                        (df3Status.downloaded_bytes / df3Status.total_bytes) * 100,
                                      ),
                                    )
                                  : 0
                              }%`
                            : 'Install Ultra Pack'}
                        </button>
                      )}
                    </div>
                  </div>

                  {(df3Busy || df3Status.installing) && df3Status.total_bytes > 0 && (
                    <div className="h-1 w-full overflow-hidden rounded-full bg-surface-active">
                      <div
                        className="h-full bg-accent transition-all"
                        style={{
                          width: `${Math.max(
                            4,
                            Math.min(
                              100,
                              Math.round(
                                (df3Status.downloaded_bytes / df3Status.total_bytes) * 100,
                              ),
                            ),
                          )}%`,
                        }}
                      />
                    </div>
                  )}
                </div>
              )}
            </div>
          </section>
        )}
      </div>
    </div>
  );
}
