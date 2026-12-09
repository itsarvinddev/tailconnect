import type {
  AuditLogEntry,
  HealthResponse,
  SystemReadinessResponse,
  TailnetStatusResponse,
  TelemetryStatus,
  UpdateCheckResponse,
} from '@tailassist/protocol';
import {
  CheckCircle2,
  Download,
  Eye,
  History,
  Lock,
  Network,
  Radio,
  RefreshCw,
  ShieldAlert,
  ShieldCheck,
  Terminal,
} from 'lucide-react';
import { useCallback, useEffect, useState } from 'react';
import { DeviceInvitesPanel } from '../../components/tailnet/DeviceInvitesPanel';
import { api } from '../../lib/api';

interface SettingsPanelProps {
  health: HealthResponse | null;
  tailnetStatus?: TailnetStatusResponse | null;
  auditLogs?: AuditLogEntry[];
  onRefreshHost?: () => Promise<void>;
}

type PayloadTab = 'heartbeat' | 'session_end';

const PRIVACY_GUARANTEES = [
  'Zero PII collected: no IPs, emails, tailnet names, machine hostnames, room tokens, clipboard contents, or filenames.',
  'Rotating monthly install hash derived via SHA-256(local_0600_seed + ":" + YYYY-MM) — no cross-month tracking.',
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
  const [status, setStatus] = useState<TelemetryStatus | null>(null);
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [funnelBusy, setFunnelBusy] = useState(false);
  const [readiness, setReadiness] = useState<SystemReadinessResponse | null>(null);
  const [readinessLoading, setReadinessLoading] = useState(false);
  const [updateInfo, setUpdateInfo] = useState<UpdateCheckResponse | null>(null);
  const [checkingUpdate, setCheckingUpdate] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [payloadTab, setPayloadTab] = useState<PayloadTab>('heartbeat');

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
      const next = await api.getSystemReadiness();
      setReadiness(next);
    } catch {
      // Non-fatal: Settings still renders telemetry and tailnet controls.
    } finally {
      setReadinessLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadSettings();
    void loadReadiness();
  }, [loadSettings, loadReadiness]);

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
    <div className="space-y-6">
      <div className="grid gap-6 lg:grid-cols-12">
        {/* Privacy & Telemetry Toggle Card */}
        <section className="rounded-2xl border border-slate-800/80 bg-slate-900/70 p-6 lg:col-span-7">
          <div className="flex flex-wrap items-start justify-between gap-4">
            <div>
              <p className="text-xs font-semibold uppercase tracking-wider text-sky-400">
                Privacy &amp; Proof-of-Work Metrics
              </p>
              <h2 className="mt-1 text-lg font-semibold text-white">Anonymous Telemetry</h2>
              <p className="mt-1 text-xs text-slate-400">
                Helps verify real-world active installs, OS breakdown, and Direct WebRTC P2P rates
                on our public transparency page without collecting any personal data.
              </p>
            </div>

            <button
              type="button"
              onClick={() => void loadSettings()}
              disabled={loading}
              className="inline-flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-800/80 px-2.5 py-1.5 text-xs font-medium text-slate-200 transition hover:border-slate-600 hover:bg-slate-800 disabled:opacity-50"
            >
              <RefreshCw className={`h-3.5 w-3.5 ${loading ? 'animate-spin' : ''}`} />
              Refresh
            </button>
          </div>

          {/* Main Switch Row */}
          <div className="mt-5 flex items-center justify-between gap-4 rounded-xl border border-slate-800 bg-slate-950/70 p-4">
            <div>
              <p className="text-sm font-medium text-white">
                Share anonymous daily heartbeat &amp; session transport counters
              </p>
              <p className="mt-1 text-xs text-slate-400">
                {status?.locked_by_env
                  ? `Locked off by ${status.lock_reason}=1 in the host environment.`
                  : status?.enabled
                    ? 'Enabled. Sends at most 1 heartbeat/day and coarse session buckets.'
                    : 'Disabled. No telemetry events will be transmitted from this host.'}
              </p>
            </div>

            <button
              type="button"
              role="switch"
              aria-checked={status?.enabled ?? false}
              aria-label="Toggle anonymous telemetry"
              disabled={loading || saving || !status || status.locked_by_env}
              onClick={() => void handleToggle()}
              className={`relative inline-flex h-7 w-12 shrink-0 items-center rounded-full border transition focus:outline-none focus:ring-2 focus:ring-sky-500/40 disabled:cursor-not-allowed disabled:opacity-50 ${
                status?.enabled
                  ? 'border-emerald-500/50 bg-emerald-500'
                  : 'border-slate-700 bg-slate-800'
              }`}
            >
              <span
                className={`inline-block h-5 w-5 rounded-full bg-white shadow transition-transform ${
                  status?.enabled ? 'translate-x-6' : 'translate-x-1'
                }`}
              />
            </button>
          </div>

          {status?.locked_by_env && (
            <div className="mt-4 flex items-center gap-2.5 rounded-xl border border-amber-500/30 bg-amber-500/10 px-4 py-3 text-xs text-amber-200">
              <Lock className="h-4 w-4 shrink-0 text-amber-400" />
              <span>
                Environment variable <span className="font-mono">{status.lock_reason}</span> is set.
                TailAssist honors this unconditionally and keeps telemetry off.
              </span>
            </div>
          )}

          {health?.mode === 'dev-local' && (
            <div className="mt-4 flex items-center gap-2.5 rounded-xl border border-sky-500/20 bg-sky-500/5 px-4 py-3 text-xs text-sky-200">
              <Terminal className="h-4 w-4 shrink-0 text-sky-400" />
              <span>
                Running in <span className="font-mono">--dev-local</span> mode: telemetry defaults
                to disabled and uses the <span className="font-mono">noop</span> reporter unless{' '}
                <span className="font-mono">TAILASSIST_TELEMETRY_ENDPOINT</span> is configured.
              </span>
            </div>
          )}

          {error && (
            <div className="mt-4 flex items-center gap-2.5 rounded-xl border border-rose-500/30 bg-rose-500/10 px-4 py-3 text-xs text-rose-200">
              <ShieldAlert className="h-4 w-4 shrink-0 text-rose-400" />
              <span>{error}</span>
            </div>
          )}

          {/* Status Metadata Grid */}
          <dl className="mt-5 grid gap-3 sm:grid-cols-2">
            <div className="rounded-xl border border-slate-800 bg-slate-950/60 p-3">
              <dt className="text-xs text-slate-400">Collector Backend</dt>
              <dd className="mt-1 font-mono text-sm text-sky-300">{status?.backend ?? '—'}</dd>
              <p className="mt-0.5 truncate font-mono text-[11px] text-slate-500">
                {status?.endpoint || 'Local noop (no outbound requests)'}
              </p>
            </div>
            <div className="rounded-xl border border-slate-800 bg-slate-950/60 p-3">
              <dt className="text-xs text-slate-400">Rotating Monthly Hash</dt>
              <dd className="mt-1 font-mono text-sm text-slate-100">
                {status?.install_hash_preview || '—'}
              </dd>
              <p className="mt-0.5 text-[11px] text-slate-500">
                Month bucket: <span className="font-mono">{status?.current_month || '—'}</span>
              </p>
            </div>
            <div className="rounded-xl border border-slate-800 bg-slate-950/60 p-3">
              <dt className="text-xs text-slate-400">Last Daily Heartbeat</dt>
              <dd className="mt-1 font-mono text-sm text-slate-100">
                {status?.last_heartbeat_day || 'Not sent yet'}
              </dd>
            </div>
            <div className="rounded-xl border border-slate-800 bg-slate-950/60 p-3">
              <dt className="text-xs text-slate-400">Persistence File Mode</dt>
              <dd className="mt-1 font-mono text-sm text-emerald-300">0600 (owner-only)</dd>
            </div>
          </dl>
        </section>

        {/* Privacy Guardrails Card */}
        <section className="rounded-2xl border border-slate-800/80 bg-slate-900/70 p-6 lg:col-span-5">
          <div className="flex items-center gap-2.5">
            <ShieldCheck className="h-5 w-5 text-emerald-400" />
            <div>
              <p className="text-xs font-semibold uppercase tracking-wider text-emerald-400">
                Non-Negotiables
              </p>
              <h2 className="text-lg font-semibold text-white">Privacy Guardrails</h2>
            </div>
          </div>

          <ul className="mt-5 space-y-3 text-xs leading-relaxed text-slate-300">
            {PRIVACY_GUARANTEES.map((item) => (
              <li key={item} className="flex items-start gap-2.5">
                <CheckCircle2 className="mt-0.5 h-4 w-4 shrink-0 text-emerald-400" />
                <span>{item}</span>
              </li>
            ))}
          </ul>
        </section>
      </div>

      {/* Exact Payload Transparency Inspector */}
      <section className="rounded-2xl border border-slate-800/80 bg-slate-900/70 p-6">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2.5">
            <Eye className="h-5 w-5 text-sky-400" />
            <div>
              <h3 className="text-base font-semibold text-white">Exact Wire Payload Inspector</h3>
              <p className="text-xs text-slate-400">
                Inspect the exact JSON fields sent when telemetry is enabled. Unknown fields are
                rejected server-side.
              </p>
            </div>
          </div>

          <div className="inline-flex rounded-xl border border-slate-800 bg-slate-950 p-1 text-xs">
            <button
              type="button"
              onClick={() => setPayloadTab('heartbeat')}
              className={`rounded-lg px-3 py-1.5 font-medium transition ${
                payloadTab === 'heartbeat'
                  ? 'bg-sky-500/20 text-sky-200'
                  : 'text-slate-400 hover:text-slate-200'
              }`}
            >
              Daily Heartbeat
            </button>
            <button
              type="button"
              onClick={() => setPayloadTab('session_end')}
              className={`rounded-lg px-3 py-1.5 font-medium transition ${
                payloadTab === 'session_end'
                  ? 'bg-sky-500/20 text-sky-200'
                  : 'text-slate-400 hover:text-slate-200'
              }`}
            >
              Session End Counter
            </button>
          </div>
        </div>

        <pre className="mt-4 overflow-x-auto rounded-xl border border-slate-800 bg-slate-950 p-4 font-mono text-xs leading-relaxed text-sky-200">
          {activePayload ? JSON.stringify(activePayload, null, 2) : 'Loading payload preview...'}
        </pre>
      </section>

      {/* Network & Tailnet Diagnostics */}
      {tailnetStatus && (
        <section className="rounded-2xl border border-slate-800/80 bg-slate-900/70 p-6">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div className="flex items-center gap-2.5">
              <Network className="h-5 w-5 text-sky-400" />
              <div>
                <h3 className="text-base font-semibold text-white">Tailnet &amp; Guest Funnel</h3>
                <p className="text-xs text-slate-400">
                  {tailnetStatus.magic_dns_name || tailnetStatus.hostname} ·{' '}
                  {tailnetStatus.tailnet_ips?.join(', ') || tailnetStatus.mode}
                </p>
              </div>
            </div>

            {tailnetStatus.mode === 'tailnet' && tailnetStatus.ready && (
              <button
                type="button"
                disabled={
                  funnelBusy ||
                  (!tailnetStatus.funnel_active && !tailnetStatus.capabilities?.funnel_capable)
                }
                onClick={() => void handleToggleFunnel()}
                className="inline-flex items-center gap-1.5 rounded-xl border border-slate-700 bg-slate-950 px-3.5 py-2 text-xs font-medium text-slate-200 hover:border-sky-500/50 disabled:opacity-50"
              >
                <Radio className="h-3.5 w-3.5 text-sky-400" />
                {tailnetStatus.funnel_active ? 'Stop Public Funnel' : 'Enable Public Funnel'}
              </button>
            )}
          </div>

          <dl className="mt-4 grid gap-3 text-xs sm:grid-cols-3">
            <div className="rounded-xl border border-slate-800 bg-slate-950/60 p-3">
              <dt className="text-slate-400">MagicDNS / HTTPS</dt>
              <dd className="mt-1 font-mono text-slate-200">
                {tailnetStatus.capabilities?.magic_dns_enabled ? 'MagicDNS OK' : 'MagicDNS Off'} ·{' '}
                {tailnetStatus.capabilities?.https_enabled ? 'HTTPS OK' : 'HTTPS Off'}
              </dd>
            </div>
            <div className="rounded-xl border border-slate-800 bg-slate-950/60 p-3">
              <dt className="text-slate-400">Public Funnel ACL</dt>
              <dd className="mt-1 font-mono text-slate-200">
                {tailnetStatus.capabilities?.funnel_capable ? 'Enabled' : 'Not granted in ACL'}
              </dd>
            </div>
            <div className="rounded-xl border border-slate-800 bg-slate-950/60 p-3">
              <dt className="text-slate-400">DNS-Bypass Proxy</dt>
              <dd className="mt-1 font-mono text-slate-200">
                {tailnetStatus.loopback_proxy_addr || 'Inactive'}
              </dd>
            </div>
          </dl>
        </section>
      )}

      <DeviceInvitesPanel />

      {/* Host Readiness & OS Permissions Checklist */}
      <section className="rounded-2xl border border-slate-800/80 bg-slate-900/70 p-6">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2.5">
            <ShieldCheck className="h-5 w-5 text-emerald-400" />
            <div>
              <div className="flex items-center gap-2">
                <h3 className="text-base font-semibold text-white">
                  Host Readiness &amp; Permissions
                </h3>
                {readiness && (
                  <span
                    className={`rounded-full px-2 py-0.5 font-mono text-[10px] ${
                      readiness.all_ready
                        ? 'border border-emerald-500/30 bg-emerald-500/10 text-emerald-300'
                        : 'border border-amber-500/30 bg-amber-500/10 text-amber-200'
                    }`}
                  >
                    {readiness.all_ready ? 'all ready' : 'attention needed'}
                  </span>
                )}
              </div>
              <p className="text-xs text-slate-400">
                Live OS capability probes for screen capture, desktop audio, remote HID control, and
                clipboard sync. Panic hotkey:{' '}
                <span className="font-mono text-slate-300">
                  {readiness?.panic_hotkey ?? 'Ctrl+Alt+Shift+Backspace'}
                </span>
              </p>
            </div>
          </div>

          <button
            type="button"
            disabled={readinessLoading}
            onClick={() => void loadReadiness()}
            className="inline-flex items-center gap-1.5 rounded-xl border border-slate-700 bg-slate-950 px-3.5 py-2 text-xs font-medium text-slate-200 transition hover:border-sky-500/50 disabled:opacity-50"
          >
            <RefreshCw className={`h-3.5 w-3.5 ${readinessLoading ? 'animate-spin' : ''}`} />
            Re-check
          </button>
        </div>

        {readiness && readiness.checks.length > 0 && (
          <div className="mt-4 grid gap-2.5 sm:grid-cols-2">
            {readiness.checks.map((chk) => (
              <div
                key={chk.id}
                className={`rounded-xl border p-3.5 text-xs ${
                  chk.ready
                    ? 'border-slate-800 bg-slate-950/60'
                    : 'border-amber-500/30 bg-amber-500/5'
                }`}
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="font-medium text-white">{chk.title}</span>
                  <span
                    className={`inline-flex items-center gap-1 rounded-full px-2 py-0.5 font-mono text-[10px] ${
                      chk.ready
                        ? 'bg-emerald-500/15 text-emerald-300'
                        : 'bg-amber-500/15 text-amber-200'
                    }`}
                  >
                    {chk.ready ? 'ready' : chk.required ? 'action needed' : 'optional'}
                  </span>
                </div>
                <p className="mt-1 font-mono text-[11px] text-slate-400">{chk.detail}</p>
                {chk.guidance && (
                  <p className="mt-1.5 text-[11px] text-amber-200/90">{chk.guidance}</p>
                )}
              </div>
            ))}
          </div>
        )}
      </section>

      {/* App Version & Verified Release Updates */}
      <section className="rounded-2xl border border-slate-800/80 bg-slate-900/70 p-6">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2.5">
            <Download className="h-5 w-5 text-sky-400" />
            <div>
              <h3 className="text-base font-semibold text-white">App Version &amp; Updates</h3>
              <p className="text-xs text-slate-400">
                Running{' '}
                <span className="font-mono text-slate-200">{health?.version ?? '0.1.0-dev'}</span> ·{' '}
                {health?.host_os ?? 'host'} · SHA-256 verified release manifest checks.
              </p>
            </div>
          </div>

          <button
            type="button"
            disabled={checkingUpdate}
            onClick={() => void handleCheckUpdates()}
            className="inline-flex items-center gap-1.5 rounded-xl border border-slate-700 bg-slate-950 px-3.5 py-2 text-xs font-medium text-slate-200 transition hover:border-sky-500/50 disabled:opacity-50"
          >
            <RefreshCw className={`h-3.5 w-3.5 ${checkingUpdate ? 'animate-spin' : ''}`} />
            {checkingUpdate ? 'Checking...' : 'Check for Updates'}
          </button>
        </div>

        {updateInfo && (
          <div className="mt-4 rounded-xl border border-slate-800 bg-slate-950/70 p-3.5 text-xs">
            {updateInfo.disabled ? (
              <p className="text-slate-400">
                Update checks are disabled by host environment (TAILASSIST_NO_UPDATE_CHECK=1).
              </p>
            ) : updateInfo.error ? (
              <p className="text-amber-200">{updateInfo.error}</p>
            ) : updateInfo.update_available ? (
              <div className="flex flex-wrap items-center justify-between gap-3">
                <div className="space-y-1">
                  <p className="font-semibold text-emerald-300">
                    Update available: {updateInfo.latest_version}
                  </p>
                  {updateInfo.artifact_name && (
                    <p className="font-mono text-[11px] text-slate-400">
                      {updateInfo.artifact_name}
                      {updateInfo.artifact_sha256
                        ? ` · sha256:${updateInfo.artifact_sha256.slice(0, 12)}…`
                        : ''}
                    </p>
                  )}
                </div>
                {updateInfo.download_url && (
                  <a
                    href={updateInfo.download_url}
                    target="_blank"
                    rel="noreferrer"
                    className="inline-flex items-center gap-1.5 rounded-xl bg-sky-500 px-3.5 py-1.5 text-xs font-semibold text-slate-950 hover:bg-sky-400"
                  >
                    <Download className="h-3.5 w-3.5" />
                    Download
                  </a>
                )}
              </div>
            ) : (
              <p className="text-emerald-300">
                Up to date ({updateInfo.latest_version ?? updateInfo.current_version}).
              </p>
            )}
          </div>
        )}
      </section>

      {/* Security Audit Log (SQLite) */}
      <section className="rounded-2xl border border-slate-800/80 bg-slate-900/70 p-6">
        <div className="flex items-center gap-2.5">
          <History className="h-5 w-5 text-emerald-400" />
          <div>
            <h3 className="text-base font-semibold text-white">
              Security Audit Log ({auditLogs.length})
            </h3>
            <p className="text-xs text-slate-400">
              Recent approvals, permission toggles, and room events stored locally in SQLite.
            </p>
          </div>
        </div>
        {auditLogs.length === 0 ? (
          <p className="mt-4 text-xs text-slate-500">No audit events recorded yet.</p>
        ) : (
          <div className="mt-4 max-h-60 divide-y divide-slate-800/70 overflow-y-auto rounded-xl border border-slate-800 bg-slate-950/60 text-xs">
            {auditLogs.map((entry) => (
              <div key={entry.id} className="flex items-center justify-between gap-3 px-3.5 py-2">
                <span className="font-mono text-sky-300">{entry.action}</span>
                <span className="truncate text-slate-400">{entry.actor_id}</span>
                <span className="shrink-0 font-mono text-[11px] text-slate-500">
                  {new Date(entry.created_at).toLocaleTimeString()}
                </span>
              </div>
            ))}
          </div>
        )}
      </section>
    </div>
  );
}
