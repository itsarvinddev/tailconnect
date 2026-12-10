import type { PublicStatsResponse } from './types';

export interface ShieldsBadgePayload {
  schemaVersion: 1;
  label: string;
  message: string;
  color: string;
}

export type BadgeMetric = 'nodes' | 'sessions' | 'p2p' | 'stars' | 'downloads' | 'version';

/** Formats counts cleanly for Shields.io badges (e.g. 940 -> "940", 1700 -> "1.7k"). */
export function formatCompactCount(value: number): string {
  const safe = Math.max(0, Math.floor(Number.isFinite(value) ? value : 0));
  if (safe < 1_000) return String(safe);
  if (safe < 1_000_000) {
    const k = safe / 1_000;
    const rounded = k >= 100 ? Math.round(k).toString() : k.toFixed(1).replace(/\.0$/, '');
    return `${rounded}k`;
  }
  const m = safe / 1_000_000;
  const rounded = m >= 100 ? Math.round(m).toString() : m.toFixed(1).replace(/\.0$/, '');
  return `${rounded}M`;
}

/**
 * Builds a Shields.io Endpoint v1 JSON payload from aggregated zero-PII public stats.
 * Returns null for unsupported badge names so the worker emits HTTP 404.
 */
export function buildShieldsBadge(
  metric: string,
  stats: PublicStatsResponse,
): ShieldsBadgePayload | null {
  switch (metric as BadgeMetric) {
    case 'nodes':
      return {
        schemaVersion: 1,
        label: 'active nodes (30d)',
        message: formatCompactCount(stats.installs.mau_30d),
        color: '2563eb',
      };
    case 'sessions':
      return {
        schemaVersion: 1,
        label: 'sessions (30d)',
        message: formatCompactCount(stats.sessions.last_30d),
        color: '10b981',
      };
    case 'p2p': {
      const pct = Math.max(0, Math.min(100, Math.round(stats.sessions.direct_p2p_pct)));
      return {
        schemaVersion: 1,
        label: 'direct P2P',
        message: `${pct}%`,
        color: pct >= 80 ? '10b981' : pct >= 50 ? 'f59e0b' : '64748b',
      };
    }
    case 'stars':
      return {
        schemaVersion: 1,
        label: 'stars',
        message: formatCompactCount(stats.github.stars),
        color: 'f59e0b',
      };
    case 'downloads':
      return {
        schemaVersion: 1,
        label: 'downloads',
        message: formatCompactCount(stats.github.total_downloads),
        color: '6366f1',
      };
    case 'version':
      return {
        schemaVersion: 1,
        label: 'release',
        message: stats.github.latest_version || 'dev',
        color: '3b82f6',
      };
    default:
      return null;
  }
}
