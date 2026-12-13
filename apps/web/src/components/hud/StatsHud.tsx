import { Check, ChevronDown, ChevronUp, Copy, RefreshCw } from 'lucide-react';
import type { JSX } from 'react';
import { useEffect, useRef, useState } from 'react';
import { buildDiagnosticsReport } from '../../lib/diagnostics';
import { t } from '../../lib/i18n';
import type { StreamStats } from '../../lib/rtcStats';
import { sampleStreamStats } from '../../lib/rtcStats';
import { Button } from '../ui/Button';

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
            className: 'tabular-nums text-ink',
          },
          {
            key: 'resolution',
            label: t('hud.resolution'),
            value: `${stats.width}×${stats.height}`,
            className: 'tabular-nums text-ink',
          },
          {
            key: 'fps',
            label: t('hud.fps'),
            value: `${formatFixed(stats.fps, 0)} fps`,
            className: 'tabular-nums text-ink',
          },
          {
            key: 'bitrate',
            label: t('hud.bitrate'),
            value: `${formatFixed(stats.bitrateKbps / 1000, 1)} Mbps`,
            className: 'tabular-nums text-ink',
          },
          {
            key: 'rtt',
            label: t('hud.rtt'),
            value: `${formatFixed(rttMs, 0)} ms`,
            className: `tabular-nums ${TONE_CLASS[quality]}`,
          },
          {
            key: 'loss',
            label: t('hud.loss'),
            value: `${formatFixed(lossPct, 1)} %`,
            className: `tabular-nums ${TONE_CLASS[quality]}`,
          },
        ]
      : [];

  return (
    <div
      role="status"
      aria-live="polite"
      aria-label={t('hud.title')}
      className={`space-y-4 text-sm text-ink-2 ${className}`}
    >
      {cells.length && stats ? (
        <dl data-selectable className="space-y-3">
          <div className="flex items-center justify-between gap-4">
            <dt>{t('hud.path')}</dt>
            <dd className="flex items-center gap-2 text-ink">
              <span className={`size-2 rounded-full ${stats.relay ? 'bg-warn' : 'bg-live'}`} />
              {t(stats.relay ? 'hud.relay' : 'hud.direct')}
            </dd>
          </div>
          {cells.map((cell) => (
            <div key={cell.key} className="flex items-center justify-between gap-4">
              <dt>{cell.label}</dt>
              <dd className={cell.className}>{cell.value}</dd>
            </div>
          ))}
        </dl>
      ) : (
        <p>{t('hud.noData')}</p>
      )}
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
            <Button type="button" onClick={() => void handleCopy()} variant="quiet">
              {copied ? (
                <Check className="size-4 text-live-text" aria-hidden="true" />
              ) : (
                <Copy className="size-4" aria-hidden="true" />
              )}
              {copied ? t('common.copied') : t('diag.copyForAI')}
            </Button>
          </div>

          <p className="text-[13px] text-ink-3">{t('diag.redacted')}</p>
          {copied && <p className="text-[13px] text-live-text">{t('diag.copied')}</p>}
        </div>
      )}
    </div>
  );
}
