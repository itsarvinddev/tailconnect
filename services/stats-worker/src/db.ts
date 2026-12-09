import type { TelemetryEvent } from '@tailassist/protocol';
import type { D1Database, GitHubSnapshot, PublicStatsResponse } from './types';

export async function recordHeartbeat(db: D1Database, ev: TelemetryEvent): Promise<void> {
  const month = ev.day.slice(0, 7);
  await db
    .prepare(
      `INSERT INTO active_installs (day, month, install_hash, os, arch, app_version)
       VALUES (?, ?, ?, ?, ?, ?)
       ON CONFLICT(day, install_hash) DO UPDATE SET
         os = excluded.os,
         arch = excluded.arch,
         app_version = excluded.app_version`,
    )
    .bind(ev.day, month, ev.install_hash, ev.os, ev.arch, ev.app_version)
    .run();
}

export async function recordSessionEnd(db: D1Database, ev: TelemetryEvent): Promise<void> {
  const metrics = [
    'session:total',
    `session:mode:${ev.mode}`,
    `session:conn:${ev.connection}`,
    `session:participants:${ev.participants_bucket}`,
    `session:duration:${ev.duration_bucket}`,
  ];

  const stmt = `INSERT INTO counters (day, metric, count)
    VALUES (?, ?, 1)
    ON CONFLICT(day, metric) DO UPDATE SET count = count + 1`;

  await db.batch(metrics.map((metric) => db.prepare(stmt).bind(ev.day, metric)));
}

export async function upsertGitHubSnapshot(
  db: D1Database,
  snapshot: GitHubSnapshot,
): Promise<void> {
  await db
    .prepare(
      `INSERT INTO github_snapshot (
         id, repo, stars, forks, latest_version,
         total_release_downloads, package_downloads_json, synced_at
       ) VALUES (1, ?, ?, ?, ?, ?, ?, ?)
       ON CONFLICT(id) DO UPDATE SET
         repo = excluded.repo,
         stars = excluded.stars,
         forks = excluded.forks,
         latest_version = excluded.latest_version,
         total_release_downloads = excluded.total_release_downloads,
         package_downloads_json = excluded.package_downloads_json,
         synced_at = excluded.synced_at`,
    )
    .bind(
      snapshot.repo,
      snapshot.stars,
      snapshot.forks,
      snapshot.latest_version,
      snapshot.total_release_downloads,
      JSON.stringify(snapshot.package_downloads ?? {}),
      snapshot.synced_at,
    )
    .run();
}

interface GitHubRow {
  repo: string;
  stars: number;
  forks: number;
  latest_version: string;
  total_release_downloads: number;
  package_downloads_json: string;
  synced_at: string;
}

interface CountRow {
  cnt: number;
}

interface OSCountRow {
  os: string;
  cnt: number;
}

interface MetricTotalRow {
  metric: string;
  total: number;
}

export async function queryPublicStats(
  db: D1Database,
  now: Date,
  defaultRepo: string,
): Promise<PublicStatsResponse> {
  const today = formatUTCDay(now);
  const currentMonth = today.slice(0, 7);
  const since30d = formatUTCDay(new Date(now.getTime() - 29 * 24 * 60 * 60 * 1000));

  const [ghRow, dauRow, mauMonthRow, mau30Row, osRows, counterRows, sessions30Row] =
    await Promise.all([
      db
        .prepare(
          `SELECT repo, stars, forks, latest_version, total_release_downloads,
                  package_downloads_json, synced_at
           FROM github_snapshot WHERE id = 1`,
        )
        .first<GitHubRow>(),
      db
        .prepare('SELECT COUNT(DISTINCT install_hash) AS cnt FROM active_installs WHERE day = ?')
        .bind(today)
        .first<CountRow>(),
      db
        .prepare('SELECT COUNT(DISTINCT install_hash) AS cnt FROM active_installs WHERE month = ?')
        .bind(currentMonth)
        .first<CountRow>(),
      db
        .prepare('SELECT COUNT(DISTINCT install_hash) AS cnt FROM active_installs WHERE day >= ?')
        .bind(since30d)
        .first<CountRow>(),
      db
        .prepare(
          `SELECT os, COUNT(DISTINCT install_hash) AS cnt
           FROM active_installs WHERE day >= ? GROUP BY os`,
        )
        .bind(since30d)
        .all<OSCountRow>(),
      db
        .prepare('SELECT metric, SUM(count) AS total FROM counters GROUP BY metric')
        .all<MetricTotalRow>(),
      db
        .prepare(
          `SELECT COALESCE(SUM(count), 0) AS cnt
           FROM counters WHERE metric = 'session:total' AND day >= ?`,
        )
        .bind(since30d)
        .first<CountRow>(),
    ]);

  const osBreakdown = { darwin: 0, windows: 0, linux: 0 };
  for (const row of osRows.results ?? []) {
    if (row.os === 'darwin' || row.os === 'windows' || row.os === 'linux') {
      osBreakdown[row.os] = Number(row.cnt ?? 0);
    }
  }

  const counters = new Map<string, number>();
  for (const row of counterRows.results ?? []) {
    counters.set(row.metric, Number(row.total ?? 0));
  }
  const getMetric = (key: string): number => counters.get(key) ?? 0;

  const p2pDirect = getMetric('session:conn:p2p_direct');
  const derpRelay = getMetric('session:conn:derp_relay');
  const funnelFallback = getMetric('session:conn:funnel_fallback');
  const totalConn = p2pDirect + derpRelay + funnelFallback;
  const directP2PPct = totalConn > 0 ? Math.round((p2pDirect / totalConn) * 1000) / 10 : 0;

  let packageDownloads: Record<string, number> = {};
  if (ghRow?.package_downloads_json) {
    try {
      const parsed = JSON.parse(ghRow.package_downloads_json) as Record<string, unknown>;
      for (const [k, v] of Object.entries(parsed)) {
        if (typeof v === 'number' && Number.isFinite(v) && v >= 0) {
          packageDownloads[k] = v;
        }
      }
    } catch {
      packageDownloads = {};
    }
  }
  const pkgSum = Object.values(packageDownloads).reduce((sum, n) => sum + n, 0);
  const releaseDownloads = Number(ghRow?.total_release_downloads ?? 0);
  const repo = ghRow?.repo || defaultRepo;

  return {
    schema_version: 1,
    generated_at: now.toISOString(),
    privacy: {
      zero_pii: true,
      ip_discarded: true,
      hash_rotation: 'monthly',
      source_repo: `https://github.com/${repo}`,
    },
    github: {
      repo,
      latest_version: ghRow?.latest_version ?? '',
      stars: Number(ghRow?.stars ?? 0),
      forks: Number(ghRow?.forks ?? 0),
      total_release_downloads: releaseDownloads,
      package_downloads: packageDownloads,
      total_downloads: releaseDownloads + pkgSum,
      synced_at: ghRow?.synced_at ?? null,
    },
    installs: {
      dau: Number(dauRow?.cnt ?? 0),
      mau_current_month: Number(mauMonthRow?.cnt ?? 0),
      mau_30d: Number(mau30Row?.cnt ?? 0),
      os_breakdown_30d: osBreakdown,
    },
    sessions: {
      total: getMetric('session:total'),
      last_30d: Number(sessions30Row?.cnt ?? 0),
      direct_p2p_pct: directP2PPct,
      by_mode: {
        own_device: getMetric('session:mode:own_device'),
        meet_guest: getMetric('session:mode:meet_guest'),
        group_meet: getMetric('session:mode:group_meet'),
      },
      by_connection: {
        p2p_direct: p2pDirect,
        derp_relay: derpRelay,
        funnel_fallback: funnelFallback,
      },
      by_participants_bucket: {
        '2': getMetric('session:participants:2'),
        '3_4': getMetric('session:participants:3_4'),
        '5_6': getMetric('session:participants:5_6'),
        '7_plus': getMetric('session:participants:7_plus'),
      },
      by_duration_bucket: {
        lt_5m: getMetric('session:duration:lt_5m'),
        '5m_30m': getMetric('session:duration:5m_30m'),
        '30m_2h': getMetric('session:duration:30m_2h'),
        gt_2h: getMetric('session:duration:gt_2h'),
      },
    },
  };
}

export function formatUTCDay(date: Date): string {
  return date.toISOString().slice(0, 10);
}
