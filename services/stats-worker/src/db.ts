import type { TelemetryEvent } from '@tailconnect/protocol';
import { classifyReleaseAsset, UPDATE_MANIFEST_ASSET } from './assets';
import type {
  CrashEvent,
  D1Database,
  DownloadFormat,
  GitHubSnapshot,
  PublicStatsResponse,
  ReleaseAssetCount,
  SiteEvent,
} from './types';

const DAY_MS = 24 * 60 * 60 * 1000;
const CRASH_INSTALL_RETENTION_DAYS = 60;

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

export async function recordCrash(db: D1Database, ev: CrashEvent): Promise<void> {
  await db.batch([
    db
      .prepare(
        `INSERT INTO crash_groups (
           fingerprint, component, kind, error_class, frames_json, first_seen_day, last_seen_day
         ) VALUES (?, ?, ?, ?, ?, ?, ?)
         ON CONFLICT(fingerprint) DO UPDATE SET
           last_seen_day = MAX(crash_groups.last_seen_day, excluded.last_seen_day)`,
      )
      .bind(
        ev.fingerprint,
        ev.component,
        ev.kind,
        ev.error_class,
        JSON.stringify(ev.frames),
        ev.day,
        ev.day,
      ),
    db
      .prepare(
        `INSERT INTO crash_daily (day, fingerprint, app_version, os, arch, count)
         VALUES (?, ?, ?, ?, ?, 1)
         ON CONFLICT(day, fingerprint, app_version, os, arch) DO UPDATE SET count = count + 1`,
      )
      .bind(ev.day, ev.fingerprint, ev.app_version, ev.os, ev.arch),
    db
      .prepare('INSERT OR IGNORE INTO crash_installs (day, install_hash) VALUES (?, ?)')
      .bind(ev.day, ev.install_hash),
  ]);
}

export function siteMetrics(ev: SiteEvent): string[] {
  if (ev.type === 'download') {
    return [`download:${ev.asset}:${ev.source}`];
  }
  return ev.ref ? [`view:${ev.path}`, `ref:${ev.ref}`] : [`view:${ev.path}`];
}

export async function recordSiteEvent(db: D1Database, day: string, ev: SiteEvent): Promise<void> {
  const stmt = `INSERT INTO site_counters (day, metric, count)
    VALUES (?, ?, 1)
    ON CONFLICT(day, metric) DO UPDATE SET count = count + 1`;
  await db.batch(siteMetrics(ev).map((metric) => db.prepare(stmt).bind(day, metric)));
}

export async function upsertReleaseAssets(
  db: D1Database,
  assets: ReleaseAssetCount[],
  day: string,
): Promise<void> {
  const upsert = `INSERT INTO release_assets (release_tag, asset, published_at, downloads)
    VALUES (?, ?, ?, ?)
    ON CONFLICT(release_tag, asset) DO UPDATE SET
      downloads = excluded.downloads,
      published_at = excluded.published_at
    WHERE release_assets.downloads != excluded.downloads
       OR release_assets.published_at != excluded.published_at`;
  const total = assets.reduce(
    (sum, a) => (classifyReleaseAsset(a.asset) ? sum + a.downloads : sum),
    0,
  );
  await db.batch([
    ...assets.map((a) =>
      db.prepare(upsert).bind(a.release_tag, a.asset, a.published_at, a.downloads),
    ),
    db
      .prepare(
        `INSERT INTO download_daily (day, total) VALUES (?, ?)
         ON CONFLICT(day) DO UPDATE SET total = excluded.total
         WHERE download_daily.total != excluded.total`,
      )
      .bind(day, total),
  ]);
}

export async function purgeExpired(db: D1Database, now: Date): Promise<void> {
  const cutoff = formatUTCDay(new Date(now.getTime() - CRASH_INSTALL_RETENTION_DAYS * DAY_MS));
  await db.prepare('DELETE FROM crash_installs WHERE day < ?').bind(cutoff).run();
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

interface VersionRow {
  version: string;
  cnt: number;
}

interface TotalRow {
  total: number;
}

const EMPTY_FORMATS: Record<DownloadFormat, number> = {
  dmg: 0,
  zip: 0,
  app_tar_gz: 0,
  setup_exe: 0,
  deb: 0,
  rpm: 0,
  pacman: 0,
  appimage: 0,
  tar_gz: 0,
};

export function summarizeDownloads(
  assets: ReleaseAssetCount[],
  baselineTotal: number | null,
): PublicStatsResponse['downloads'] {
  const byOs = { macos: 0, windows: 0, linux: 0 };
  const byFormat = { ...EMPTY_FORMATS };
  const releases = new Map<string, { published: string; downloads: number }>();
  let total = 0;
  let updateChecks = 0;
  for (const a of assets) {
    const n = Number(a.downloads ?? 0);
    if (a.asset === UPDATE_MANIFEST_ASSET) {
      updateChecks += n;
      continue;
    }
    const kind = classifyReleaseAsset(a.asset);
    if (!kind) continue;
    total += n;
    byOs[kind.os] += n;
    byFormat[kind.format] += n;
    const rel = releases.get(a.release_tag) ?? { published: a.published_at, downloads: 0 };
    rel.downloads += n;
    releases.set(a.release_tag, rel);
  }
  const byRelease = [...releases.entries()]
    .sort((x, y) => y[1].published.localeCompare(x[1].published) || y[0].localeCompare(x[0]))
    .slice(0, 5)
    .map(([tag, r]) => ({ tag, downloads: r.downloads }));
  return {
    total,
    last_30d: baselineTotal === null ? null : Math.max(0, total - baselineTotal),
    by_os: byOs,
    by_format: byFormat,
    by_release: byRelease,
    update_checks: updateChecks,
  };
}

export async function queryPublicStats(
  db: D1Database,
  now: Date,
  defaultRepo: string,
): Promise<PublicStatsResponse> {
  const today = formatUTCDay(now);
  const currentMonth = today.slice(0, 7);
  const since30d = formatUTCDay(new Date(now.getTime() - 29 * 24 * 60 * 60 * 1000));

  const baselineDay = formatUTCDay(new Date(now.getTime() - 30 * DAY_MS));
  const [
    ghRow,
    dauRow,
    mauMonthRow,
    mau30Row,
    osRows,
    counterRows,
    sessions30Row,
    versionRows,
    assetRows,
    baselineRow,
    crashReportsRow,
    crashInstallsRow,
    conn30Rows,
  ] = await Promise.all([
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
    db
      .prepare(
        `SELECT app_version AS version, COUNT(DISTINCT install_hash) AS cnt
           FROM active_installs WHERE day >= ?
           GROUP BY app_version ORDER BY cnt DESC, version DESC LIMIT 5`,
      )
      .bind(since30d)
      .all<VersionRow>(),
    db
      .prepare('SELECT release_tag, asset, published_at, downloads FROM release_assets')
      .all<ReleaseAssetCount>(),
    db
      .prepare('SELECT total FROM download_daily WHERE day <= ? ORDER BY day DESC LIMIT 1')
      .bind(baselineDay)
      .first<TotalRow>(),
    db
      .prepare('SELECT COALESCE(SUM(count), 0) AS cnt FROM crash_daily WHERE day >= ?')
      .bind(since30d)
      .first<CountRow>(),
    db
      .prepare('SELECT COUNT(DISTINCT install_hash) AS cnt FROM crash_installs WHERE day >= ?')
      .bind(since30d)
      .first<CountRow>(),
    db
      .prepare(
        `SELECT metric, SUM(count) AS total FROM counters
         WHERE day >= ? AND metric LIKE 'session:conn:%' GROUP BY metric`,
      )
      .bind(since30d)
      .all<MetricTotalRow>(),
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
  const conn30 = new Map<string, number>();
  for (const row of conn30Rows.results ?? []) {
    conn30.set(row.metric, Number(row.total ?? 0));
  }
  const direct30 = conn30.get('session:conn:p2p_direct') ?? 0;
  const totalConn30 = [...conn30.values()].reduce((sum, n) => sum + n, 0);
  const directP2PPct = totalConn30 > 0 ? Math.round((direct30 / totalConn30) * 1000) / 10 : 0;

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
  const downloads = summarizeDownloads(
    assetRows.results ?? [],
    baselineRow ? Number(baselineRow.total) : null,
  );
  const releaseDownloads = downloads.total;
  const mau30 = Number(mau30Row?.cnt ?? 0);
  const installsWithCrash = Number(crashInstallsRow?.cnt ?? 0);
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
      mau_30d: mau30,
      os_breakdown_30d: osBreakdown,
      versions_30d: (versionRows.results ?? []).map((r) => ({
        version: r.version,
        installs: Number(r.cnt ?? 0),
      })),
    },
    downloads,
    reliability: {
      crash_reports_30d: Number(crashReportsRow?.cnt ?? 0),
      installs_with_crash_30d: installsWithCrash,
      crash_free_installs_pct_30d:
        mau30 > 0 ? Math.round((1 - Math.min(installsWithCrash, mau30) / mau30) * 1000) / 10 : null,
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

export interface AdminReport {
  generated_at: string;
  since: string;
  crashes: {
    fingerprint: string;
    component: string;
    kind: string;
    error_class: string;
    frames: string[];
    first_seen_day: string;
    last_seen_day: string;
    count: number;
    versions: Record<string, number>;
    os: Record<string, number>;
  }[];
  site: {
    pageviews: Record<string, number>;
    referrers: Record<string, number>;
    download_clicks: Record<string, number>;
  };
}

interface CrashGroupRow {
  fingerprint: string;
  component: string;
  kind: string;
  error_class: string;
  frames_json: string;
  first_seen_day: string;
  last_seen_day: string;
}

interface CrashDailyRow {
  fingerprint: string;
  app_version: string;
  os: string;
  count: number;
}

export async function queryAdminReport(
  db: D1Database,
  now: Date,
  days: number,
): Promise<AdminReport> {
  const since = formatUTCDay(new Date(now.getTime() - (days - 1) * DAY_MS));
  const [groupRows, dailyRows, siteRows] = await Promise.all([
    db
      .prepare(
        `SELECT fingerprint, component, kind, error_class, frames_json, first_seen_day, last_seen_day
         FROM crash_groups WHERE last_seen_day >= ?`,
      )
      .bind(since)
      .all<CrashGroupRow>(),
    db
      .prepare(
        `SELECT fingerprint, app_version, os, SUM(count) AS count FROM crash_daily
         WHERE day >= ? GROUP BY fingerprint, app_version, os`,
      )
      .bind(since)
      .all<CrashDailyRow>(),
    db
      .prepare(
        'SELECT metric, SUM(count) AS total FROM site_counters WHERE day >= ? GROUP BY metric',
      )
      .bind(since)
      .all<MetricTotalRow>(),
  ]);

  const crashes = (groupRows.results ?? []).map((g) => {
    const versions: Record<string, number> = {};
    const os: Record<string, number> = {};
    let count = 0;
    for (const d of dailyRows.results ?? []) {
      if (d.fingerprint !== g.fingerprint) continue;
      const n = Number(d.count ?? 0);
      count += n;
      versions[d.app_version] = (versions[d.app_version] ?? 0) + n;
      os[d.os] = (os[d.os] ?? 0) + n;
    }
    let frames: string[] = [];
    try {
      frames = JSON.parse(g.frames_json) as string[];
    } catch {
      frames = [];
    }
    return {
      fingerprint: g.fingerprint,
      component: g.component,
      kind: g.kind,
      error_class: g.error_class,
      frames,
      first_seen_day: g.first_seen_day,
      last_seen_day: g.last_seen_day,
      count,
      versions,
      os,
    };
  });
  crashes.sort((a, b) => b.count - a.count || b.last_seen_day.localeCompare(a.last_seen_day));

  const site = { pageviews: {}, referrers: {}, download_clicks: {} } as AdminReport['site'];
  for (const row of siteRows.results ?? []) {
    const n = Number(row.total ?? 0);
    const sep = row.metric.indexOf(':');
    const key = row.metric.slice(sep + 1);
    const prefix = row.metric.slice(0, sep);
    if (prefix === 'view') site.pageviews[key] = n;
    else if (prefix === 'ref') site.referrers[key] = n;
    else if (prefix === 'download') site.download_clicks[key] = n;
  }

  return { generated_at: now.toISOString(), since, crashes, site };
}

export function formatUTCDay(date: Date): string {
  return date.toISOString().slice(0, 10);
}
