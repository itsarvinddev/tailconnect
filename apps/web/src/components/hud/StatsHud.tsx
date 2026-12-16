import { Check, ChevronDown, ChevronUp, Copy, RefreshCw } from 'lucide-react';
import type { JSX } from 'react';
import { useEffect, useRef, useState } from 'react';
import { buildDiagnosticsReport } from '../../lib/diagnostics';
import { t } from '../../lib/i18n';
import type { LatencySummary, StageName } from '../../lib/latency';
import type { StreamStats } from '../../lib/rtcStats';
import { sampleStreamStats } from '../../lib/rtcStats';
import type { SessionSample } from '../../lib/sessionDiagnostics';
import { Button } from '../ui/Button';
import { type LatencySource, useStreamLatency } from './useStreamLatency';

export interface StatsHudProps {
  /** Live peer connection, when the caller already has one. May stay null forever. */
  pc?: RTCPeerConnection | null;
  /** Optional; when provided, resolve the peer connection at poll time. */
  getPc?: () => RTCPeerConnection | null;
  getLog?: () => SessionSample[];
  trackId?: string;
  hostSharing?: boolean;
  nativeShare?: { frames: number; codec?: string; fps?: number; kbps?: number };
  /** When false, render nothing and stop polling. */
  visible: boolean;
  /** Optional; measures the incoming screen's latency by stage while the panel is open. */
  latencySource?: LatencySource;
  /** Optional; show a "request keyframe" action when provided. */
  onRequestKeyframe?: () => void;
  className?: string;
}

const POLL_MS = 1000;
const FEEDBACK_MS = 2000;

type Tone = 'good' | 'warn' | 'bad' | 'idle';

interface HudSample {
  pc: RTCPeerConnection | null;
  stats: StreamStats | null;
  connectionState: string;
  iceState: string;
}

const EMPTY_SAMPLE: HudSample = { pc: null, stats: null, connectionState: '', iceState: '' };

const TONE_CLASS: Record<Tone, string> = {
  good: 'text-live-text',
  warn: 'text-warn-text',
  bad: 'text-danger-text',
  idle: 'text-ink-3',
};

function finite(value: number | null | undefined): number | null {
  return typeof value === 'number' && Number.isFinite(value) ? value : null;
}

function formatFixed(value: number | null | undefined, digits: number): string {
  const safe = finite(value);
  return safe === null ? '—' : safe.toFixed(digits);
}

/** Danger when RTT >= 260 ms or loss >= 4 %, warn at >= 120 ms / >= 1 %, else good. */
function toneFor(rttMs: number | null, lossPct: number | null): Tone {
  if (rttMs === null && lossPct === null) return 'idle';
  const rtt = rttMs ?? 0;
  const loss = lossPct ?? 0;
  if (rtt >= 260 || loss >= 4) return 'bad';
  if (rtt >= 120 || loss >= 1) return 'warn';
  return 'good';
}

const LATENCY_STAGES: readonly (readonly [StageName, string])[] = [
  ['encode', 'hud.latencyEncode'],
  ['host', 'hud.latencyHost'],
  ['network', 'hud.latencyNetwork'],
  ['buffer', 'hud.latencyBuffer'],
  ['decode', 'hud.latencyDecode'],
  ['display', 'hud.latencyDisplay'],
  ['total', 'hud.latencyTotal'],
];

export function LatencyStages({ summary }: { summary: LatencySummary }): JSX.Element | null {
  const { stages } = summary;
  const measured = LATENCY_STAGES.some(([name]) => stages[name] !== null);
  const relayed = summary.source === 'relayed';
  if (!measured && !relayed) return null;
  const notes = [
    relayed && t('hud.latencyRelayed'),
    measured && !summary.viewerTimings && t('hud.latencyNoViewer'),
    stages.total !== null && stages.encode === null && t('hud.latencyNoEncode'),
    stages.network !== null &&
      summary.clockUncertaintyMs !== null &&
      t('hud.latencyClock', { ms: formatFixed(Math.max(0.1, summary.clockUncertaintyMs), 1) }),
  ].filter((note): note is string => Boolean(note));
  return (
    <section className="space-y-2 rounded-card bg-inset p-3">
      <h4 className="font-semibold text-ink">{t('hud.latency')}</h4>
      {measured && (
        <table data-selectable className="w-full text-[13px] tabular-nums">
          <thead>
            <tr className="text-ink-3">
              <th className="text-left font-normal" />
              <th className="text-right font-normal">{t('hud.latencyTypical')}</th>
              <th className="text-right font-normal">{t('hud.latencySlow')}</th>
            </tr>
          </thead>
          <tbody>
            {LATENCY_STAGES.map(([name, label]) => {
              const value = stages[name];
              const total = name === 'total';
              return (
                <tr key={name} className={total ? 'font-medium text-ink' : undefined}>
                  <th scope="row" className="text-left font-normal">
                    {t(label)}
                  </th>
                  <td className="text-right">{value ? `${formatFixed(value.p50, 1)} ms` : '—'}</td>
                  <td className="text-right">{value ? `${formatFixed(value.p95, 1)} ms` : '—'}</td>
                </tr>
              );
            })}
          </tbody>
        </table>
      )}
      {notes.map((note) => (
        <p key={note} className="text-[13px] text-ink-3">
          {note}
        </p>
      ))}
    </section>
  );
}

function resolveConnection(
  getPc: (() => RTCPeerConnection | null) | undefined,
  pc: RTCPeerConnection | null | undefined,
): RTCPeerConnection | null {
  try {
    return getPc?.() ?? pc ?? null;
  } catch {
    return pc ?? null;
  }
}

export function StatsHud({
  pc = null,
  getPc,
  getLog,
  trackId,
  hostSharing = false,
  nativeShare,
  visible,
  latencySource,
  onRequestKeyframe,
  className = '',
}: StatsHudProps): JSX.Element | null {
  const latency = useStreamLatency(visible && !hostSharing, latencySource);
  const [sample, setSample] = useState<HudSample>(EMPTY_SAMPLE);
  const [expanded, setExpanded] = useState(false);
  const [manual, setManual] = useState('');
  const [copied, setCopied] = useState(false);
  const [keyframeAsked, setKeyframeAsked] = useState(false);

  const getPcRef = useRef(getPc);
  useEffect(() => {
    getPcRef.current = getPc;
  }, [getPc]);

  useEffect(() => {
    if (!visible) return;
    let cancelled = false;
    let inFlight = false;

    const poll = async () => {
      if (inFlight) return;
      const conn = resolveConnection(getPcRef.current, pc);
      if (!conn) {
        setSample((prev) =>
          prev.pc === null && prev.stats === null ? prev : { ...prev, pc: null, stats: null },
        );
        return;
      }

      inFlight = true;
      try {
        const report = await conn.getStats();
        if (cancelled) return;
        setSample((prev) => ({
          pc: conn,
          stats: sampleStreamStats(report, prev.pc === conn ? prev.stats : null, trackId),
          connectionState: conn.connectionState,
          iceState: conn.iceConnectionState,
        }));
      } catch {
        // Transient getStats failure — keep showing the previous sample.
      } finally {
        inFlight = false;
      }
    };

    void poll();
    const timer = window.setInterval(() => {
      void poll();
    }, POLL_MS);

    return () => {
      cancelled = true;
      window.clearInterval(timer);
    };
  }, [pc, visible, trackId]);

  useEffect(() => {
    if (!copied) return;
    const timer = window.setTimeout(() => setCopied(false), FEEDBACK_MS);
    return () => window.clearTimeout(timer);
  }, [copied]);

  useEffect(() => {
    if (!keyframeAsked) return;
    const timer = window.setTimeout(() => setKeyframeAsked(false), FEEDBACK_MS);
    return () => window.clearTimeout(timer);
  }, [keyframeAsked]);

  if (!visible) return null;

  const conn = resolveConnection(getPcRef.current, pc);
  const raw = conn !== null && sample.pc === conn ? sample.stats : null;
  const stats = nativeShare && raw ? { ...raw, sent: null } : raw;
  const hasVideo =
    stats !== null && (stats.framesDecoded > 0 || stats.width > 0 || stats.height > 0);

  const rttMs = finite(stats?.rttMs);
  const lossPct = finite(stats?.packetLossPct);
  const quality = toneFor(rttMs, lossPct);

  const handleCopy = async () => {
    const live = resolveConnection(getPcRef.current, pc);
    const report = buildDiagnosticsReport({
      userAgent: navigator.userAgent,
      connectionState: live?.connectionState ?? (sample.connectionState || 'unknown'),
      iceState: live?.iceConnectionState ?? (sample.iceState || 'unknown'),
      stats: live !== null && sample.pc === live ? stats : null,
      latency,
      samples: getLog?.(),
    });
    try {
      await navigator.clipboard.writeText(report);
      setCopied(true);
      setManual('');
    } catch {
      setCopied(false);
      setManual(report);
    }
  };

  const media = (
    direction: string,
    video: Pick<StreamStats, 'codec' | 'width' | 'height' | 'fps' | 'bitrateKbps'>,
  ) => (
    <section className="space-y-2 rounded-card bg-inset p-3">
      <h4 className="flex items-center justify-between font-semibold text-ink">
        {direction}
        <span>{video.codec}</span>
      </h4>
      <dl data-selectable className="grid grid-cols-3 gap-1 text-[13px] tabular-nums">
        {[
          [
            t('hud.resolution'),
            video.width && video.height ? `${video.width}×${video.height}` : '—',
          ],
          [t('hud.fps'), formatFixed(video.fps, 0)],
          [t('hud.bitrate'), `${formatFixed(video.bitrateKbps / 1000, 2)} Mbps`],
        ].map(([key, value]) => (
          <div key={key}>
            <dt className="text-ink-3">{key}</dt>
            <dd className="font-medium text-ink">{value}</dd>
          </div>
        ))}
      </dl>
    </section>
  );
  return (
    <section aria-label={t('hud.title')} className={`space-y-4 text-sm text-ink-2 ${className}`}>
      <Button block type="button" onClick={() => void handleCopy()} variant="quiet">
        {copied ? (
          <Check size={16} className="text-live-text" aria-hidden />
        ) : (
          <Copy size={16} aria-hidden />
        )}
        {copied ? t('common.copied') : t('diag.copyForAI')}
      </Button>
      <p className="text-[13px] text-ink-3" role="status">
        {copied ? t('diag.copied') : t('diag.redacted')}
      </p>
      {manual && (
        <label className="block">
          {t('diag.manual')}
          <textarea
            data-selectable
            className="mt-2 w-full rounded-card bg-inset p-2 font-mono text-xs"
            rows={6}
            readOnly
            value={manual}
            onFocus={(event) => event.currentTarget.select()}
          />
        </label>
      )}
      {!hostSharing && (
        <dl data-selectable className="space-y-2">
          <div className="flex justify-between">
            <dt>{t('hud.connection')}</dt>
            <dd>{conn?.connectionState || '—'}</dd>
          </div>
          <div className="flex justify-between">
            <dt>{t('hud.path')}</dt>
            <dd>{stats?.relay ? t('hud.relay') : stats?.candidateType ? t('hud.direct') : '—'}</dd>
          </div>
          <div className="flex justify-between">
            <dt>
              {t('hud.rtt')} · {t('hud.loss')}
            </dt>
            <dd className={`tabular-nums ${TONE_CLASS[quality]}`}>
              {formatFixed(rttMs, 0)} ms · {formatFixed(lossPct, 1)} %
            </dd>
          </div>
        </dl>
      )}
      {!hostSharing && hasVideo && stats && media(t('hud.inbound'), stats)}
      {!hostSharing && hasVideo && latency && <LatencyStages summary={latency} />}
      {nativeShare && (
        <section className="space-y-2 rounded-card bg-inset p-3">
          <h4 className="flex justify-between font-semibold text-ink">
            {t('hud.outbound')}
            <span>{nativeShare.codec?.toUpperCase()}</span>
          </h4>
          <dl className="space-y-1 tabular-nums" data-selectable>
            <div className="flex justify-between">
              <dt>{t('hud.frames')}</dt>
              <dd>{nativeShare.frames}</dd>
            </div>
            {!!nativeShare.fps && (
              <div className="flex justify-between">
                <dt>{t('hud.target')}</dt>
                <dd>
                  {nativeShare.fps} fps
                  {nativeShare.kbps ? ` · ${formatFixed(nativeShare.kbps / 1000, 2)} Mbps` : ''}
                </dd>
              </div>
            )}
          </dl>
        </section>
      )}
      {stats?.sent && media(t('hud.outbound'), stats.sent)}
      <Button
        block
        variant="ghost"
        aria-expanded={expanded}
        onClick={() => setExpanded((value) => !value)}
        className="justify-between!"
      >
        {t('diag.title')}
        {expanded ? <ChevronUp size={16} /> : <ChevronDown size={16} />}
      </Button>
      {expanded && (
        <div className="space-y-4">
          <dl className="grid grid-cols-2 gap-x-3 gap-y-1 text-sm">
            <div>
              <dt className="text-ink-3">{t('hud.frames')}</dt>
              <dd className="tabular-nums text-ink">{stats ? stats.framesDecoded : '—'}</dd>
            </div>
            <div>
              <dt className="text-ink-3">{t('hud.dropped')}</dt>
              <dd className="tabular-nums text-ink">{stats ? stats.framesDropped : '—'}</dd>
            </div>
            <div>
              <dt className="text-ink-3">{t('hud.jitter')}</dt>
              <dd className="tabular-nums text-ink">{`${formatFixed(stats?.jitterMs, 1)} ms`}</dd>
            </div>
            <div>
              <dt className="text-ink-3">{t('hud.path')}</dt>
              <dd className="tabular-nums text-ink">{stats?.candidateType || '—'}</dd>
            </div>
          </dl>

          <div className="flex flex-wrap items-center gap-1.5">
            {onRequestKeyframe && (
              <Button
                type="button"
                onClick={() => {
                  onRequestKeyframe();
                  setKeyframeAsked(true);
                }}
                variant="quiet"
              >
                <RefreshCw className="size-4" aria-hidden="true" />
                {keyframeAsked ? t('hud.keyframeRequested') : t('hud.requestKeyframe')}
              </Button>
            )}
          </div>
        </div>
      )}
    </section>
  );
}
