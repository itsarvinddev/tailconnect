import { Check, ChevronDown, ChevronUp, Copy, RefreshCw } from 'lucide-react';
import type { JSX } from 'react';
import { useEffect, useRef, useState } from 'react';
import { buildDiagnosticsReport } from '../../lib/diagnostics';
import { t } from '../../lib/i18n';
import type { StreamStats } from '../../lib/rtcStats';
import { sampleStreamStats } from '../../lib/rtcStats';

export interface StatsHudProps {
  /** Live peer connection, when the caller already has one. May stay null forever. */
  pc?: RTCPeerConnection | null;
  /** Optional; when provided, resolve the peer connection at poll time. */
  getPc?: () => RTCPeerConnection | null;
  /** Optional host-reported stats, forwarded to diagnostics. */
  hostStats?: unknown;
  /** When false, render nothing and stop polling. */
  visible: boolean;
  /** Optional; show a "request keyframe" action when provided. */
  onRequestKeyframe?: () => void;
  className?: string;
}

const POLL_MS = 1000;
const FEEDBACK_MS = 2000;

type Tone = 'good' | 'warn' | 'bad' | 'idle';

interface HudSample {
  /** Connection the last sample came from; null when no connection was resolvable. */
  pc: RTCPeerConnection | null;
  stats: StreamStats | null;
  /** States read at the last poll tick, used when the connection has gone away. */
  connectionState: string;
  iceState: string;
}

const EMPTY_SAMPLE: HudSample = { pc: null, stats: null, connectionState: '', iceState: '' };

const TONE_CLASS: Record<Tone, string> = {
  good: 'text-emerald-400',
  warn: 'text-amber-400',
  bad: 'text-rose-400',
  idle: 'text-slate-500',
};

function finite(value: number | null | undefined): number | null {
  return typeof value === 'number' && Number.isFinite(value) ? value : null;
}

function formatFixed(value: number | null | undefined, digits: number): string {
  const safe = finite(value);
  return safe === null ? '—' : safe.toFixed(digits);
}

/** Rose when RTT >= 260 ms or loss >= 4 %, amber at >= 120 ms / >= 1 %, else emerald. */
function toneFor(rttMs: number | null, lossPct: number | null): Tone {
  if (rttMs === null && lossPct === null) return 'idle';
  const rtt = rttMs ?? 0;
  const loss = lossPct ?? 0;
  if (rtt >= 260 || loss >= 4) return 'bad';
  if (rtt >= 120 || loss >= 1) return 'warn';
  return 'good';
}

/** Resolves the live connection, preferring the getter. Never throws. */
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
  hostStats,
  visible,
  onRequestKeyframe,
  className = '',
}: StatsHudProps): JSX.Element | null {
  const [sample, setSample] = useState<HudSample>(EMPTY_SAMPLE);
  const [expanded, setExpanded] = useState(false);
  const [copied, setCopied] = useState(false);
  const [keyframeAsked, setKeyframeAsked] = useState(false);

  // Held in a ref so an inline getter identity never restarts the poll interval.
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
        // The viewer creates its connection lazily — keep polling, show the placeholder.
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
          // Deltas only make sense against a sample from the same connection.
          stats: sampleStreamStats(report, prev.pc === conn ? prev.stats : null),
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
  }, [pc, visible]);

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
  const stats = conn !== null && sample.pc === conn ? sample.stats : null;
  const hasVideo =
    stats !== null && (stats.framesDecoded > 0 || stats.width > 0 || stats.height > 0);

  const rttMs = finite(stats?.rttMs);
  const lossPct = finite(stats?.packetLossPct);
  const quality = toneFor(rttMs, lossPct);

  const handleCopy = async () => {
    const live = resolveConnection(getPcRef.current, pc);
    const report = buildDiagnosticsReport({
      url: window.location.href,
      userAgent: navigator.userAgent,
      connectionState: live?.connectionState ?? (sample.connectionState || 'unknown'),
      iceState: live?.iceConnectionState ?? (sample.iceState || 'unknown'),
      stats: live !== null && sample.pc === live ? sample.stats : null,
      hostStats,
    });
    try {
      await navigator.clipboard.writeText(report);
      setCopied(true);
    } catch {
      setCopied(false);
    }
  };

  const cells =
    hasVideo && stats
      ? [
          {
            key: 'codec',
            label: t('hud.codec'),
            value: stats.codec || '—',
            className: 'font-mono text-slate-200',
          },
          {
            key: 'resolution',
            label: t('hud.resolution'),
            value: `${stats.width}×${stats.height}`,
            className: 'font-mono text-slate-200',
          },
          {
            key: 'fps',
            label: t('hud.fps'),
            value: `${formatFixed(stats.fps, 0)} fps`,
            className: 'text-slate-200',
          },
          {
            key: 'bitrate',
            label: t('hud.bitrate'),
            value: `${formatFixed(stats.bitrateKbps / 1000, 1)} Mbps`,
            className: 'text-slate-200',
          },
          {
            key: 'rtt',
            label: t('hud.rtt'),
            value: `${formatFixed(rttMs, 0)} ms`,
            className: TONE_CLASS[quality],
          },
          {
            key: 'loss',
            label: t('hud.loss'),
            value: `${formatFixed(lossPct, 1)} %`,
            className: TONE_CLASS[quality],
          },
        ]
      : [];

  const pillClass = stats?.relay
    ? 'border-amber-400/40 bg-amber-400/10 text-amber-200'
    : 'border-sky-500/40 bg-sky-500/10 text-sky-200';

  return (
    <div
      role="status"
      aria-live="polite"
      aria-label={t('hud.title')}
      className={`rounded-xl border border-slate-800 bg-slate-900/90 px-2.5 py-1.5 text-xs text-slate-300 ${className}`}
    >
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
        {cells.length > 0 && stats ? (
          <>
            <span
              className={`inline-flex items-center rounded-full border px-2 py-0.5 text-[10px] font-medium ${pillClass}`}
            >
              {stats.relay ? t('hud.relay') : t('hud.direct')}
            </span>
            {cells.map((cell, index) => (
              <span key={cell.key} className="inline-flex items-center gap-2">
                {index > 0 && (
                  <span aria-hidden="true" className="text-slate-700">
                    ·
                  </span>
                )}
                <span className={cell.className}>
                  <span className="sr-only">{cell.label}: </span>
                  {cell.value}
                </span>
              </span>
            ))}
          </>
        ) : (
          <span className="text-slate-500">{t('hud.noData')}</span>
        )}

        <button
          type="button"
          aria-pressed={expanded}
          aria-label={t('diag.title')}
          title={t('diag.title')}
          onClick={() => setExpanded((value) => !value)}
          className="ml-auto rounded-lg p-1 text-slate-400 motion-safe:transition-colors hover:bg-slate-800 hover:text-white"
        >
          {expanded ? (
            <ChevronUp className="h-3.5 w-3.5" aria-hidden="true" />
          ) : (
            <ChevronDown className="h-3.5 w-3.5" aria-hidden="true" />
          )}
        </button>
      </div>

      {expanded && (
        <div className="mt-1.5 space-y-1.5 border-t border-slate-800 pt-1.5">
          <dl className="grid grid-cols-2 gap-x-3 gap-y-1 text-[11px] sm:grid-cols-4">
            <div>
              <dt className="text-slate-500">{t('hud.frames')}</dt>
              <dd className="font-mono text-slate-200">{stats ? stats.framesDecoded : '—'}</dd>
            </div>
            <div>
              <dt className="text-slate-500">{t('hud.dropped')}</dt>
              <dd className="font-mono text-slate-200">{stats ? stats.framesDropped : '—'}</dd>
            </div>
            <div>
              <dt className="text-slate-500">{t('hud.jitter')}</dt>
              <dd className="font-mono text-slate-200">{`${formatFixed(stats?.jitterMs, 1)} ms`}</dd>
            </div>
            <div>
              <dt className="text-slate-500">{t('hud.path')}</dt>
              <dd className="font-mono text-slate-200">{stats?.candidateType || '—'}</dd>
            </div>
          </dl>

          <div className="flex flex-wrap items-center gap-1.5">
            {onRequestKeyframe && (
              <button
                type="button"
                onClick={() => {
                  onRequestKeyframe();
                  setKeyframeAsked(true);
                }}
                className="inline-flex items-center gap-1.5 rounded-lg border border-slate-800 bg-slate-950 px-2 py-1 text-[11px] text-slate-300 motion-safe:transition-colors hover:border-slate-700 hover:text-white"
              >
                <RefreshCw className="h-3 w-3" aria-hidden="true" />
                {keyframeAsked ? t('hud.keyframeRequested') : t('hud.requestKeyframe')}
              </button>
            )}
            <button
              type="button"
              onClick={() => void handleCopy()}
              className="inline-flex items-center gap-1.5 rounded-lg border border-sky-500/40 bg-sky-500/10 px-2 py-1 text-[11px] text-sky-200 motion-safe:transition-colors hover:bg-sky-500/20"
            >
              {copied ? (
                <Check className="h-3 w-3 text-emerald-400" aria-hidden="true" />
              ) : (
                <Copy className="h-3 w-3" aria-hidden="true" />
              )}
              {copied ? t('common.copied') : t('diag.copyForAI')}
            </button>
          </div>

          <p className="text-[11px] text-slate-500">{t('diag.redacted')}</p>
          {copied && <p className="text-[11px] text-emerald-400">{t('diag.copied')}</p>}
        </div>
      )}
    </div>
  );
}
