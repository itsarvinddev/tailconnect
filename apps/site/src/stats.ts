export interface Slice {
  label: string;
  value: number;
}

export interface StatsView {
  updated: string | null;
  downloads: {
    total: number;
    last30d: number | null;
    byOs: Slice[];
    byFormat: Slice[];
  } | null;
  latestRelease: string | null;
  stars: number | null;
  installs: { active: number; byOs: Slice[]; versions: Slice[] } | null;
  sessions: { last30d: number; directPct: number | null } | null;
  crashFreePct: number | null;
}

type Json = Record<string, unknown>;

const osNames: Record<string, string> = {
  macos: 'macOS',
  darwin: 'macOS',
  windows: 'Windows',
  linux: 'Linux',
};

const formatNames: Record<string, string> = {
  dmg: 'DMG',
  zip: 'ZIP',
  app_tar_gz: 'App archive',
  setup_exe: 'Windows installer',
  deb: 'DEB',
  rpm: 'RPM',
  pacman: 'pacman',
  appimage: 'AppImage',
  tar_gz: 'tar.gz',
};

function record(value: unknown): Json | null {
  return value && typeof value === 'object' && !Array.isArray(value) ? (value as Json) : null;
}

function count(value: unknown): number | null {
  return typeof value === 'number' && Number.isFinite(value) && value >= 0 ? value : null;
}

function text(value: unknown): string | null {
  return typeof value === 'string' && value.trim() ? value.trim() : null;
}

function slices(source: Json | null, names: Record<string, string>): Slice[] {
  if (!source) return [];
  return Object.entries(source)
    .map(([key, value]) => ({ label: names[key] ?? key, value: count(value) ?? 0 }))
    .filter((slice) => slice.value > 0)
    .sort((a, b) => b.value - a.value);
}

function versionSlices(value: unknown): Slice[] {
  if (!Array.isArray(value)) return [];
  const rows: Slice[] = [];
  for (const entry of value) {
    const row = record(entry);
    const label = text(row?.version);
    const installs = count(row?.installs);
    if (label && installs) rows.push({ label, value: installs });
  }
  return rows.sort((a, b) => b.value - a.value);
}

export function parseStats(raw: unknown): StatsView | null {
  const feed = record(raw);
  if (!feed) return null;
  const github = record(feed.github);
  const downloads = record(feed.downloads);
  const installs = record(feed.installs);
  const sessions = record(feed.sessions);
  const reliability = record(feed.reliability);
  const total = count(downloads?.total) ?? count(github?.total_downloads);
  const connections = record(sessions?.by_connection);
  const connectionTotal = connections
    ? Object.values(connections).reduce<number>((sum, value) => sum + (count(value) ?? 0), 0)
    : null;
  const directPct = count(sessions?.direct_p2p_pct);
  const active = count(installs?.mau_30d);
  const sessions30 = count(sessions?.last_30d);
  return {
    updated: text(feed.generated_at),
    downloads:
      total === null
        ? null
        : {
            total,
            last30d: count(downloads?.last_30d),
            byOs: slices(record(downloads?.by_os), osNames),
            byFormat: slices(record(downloads?.by_format), formatNames),
          },
    latestRelease: text(github?.latest_version),
    stars: count(github?.stars),
    installs:
      active === null
        ? null
        : {
            active,
            byOs: slices(record(installs?.os_breakdown_30d), osNames),
            versions: versionSlices(installs?.versions_30d),
          },
    sessions:
      sessions30 === null
        ? null
        : {
            last30d: sessions30,
            directPct: directPct !== null && (connectionTotal ?? 1) > 0 ? directPct : null,
          },
    crashFreePct: count(reliability?.crash_free_installs_pct_30d),
  };
}

const numberFormat = new Intl.NumberFormat('en-US');

export function formatCount(value: number): string {
  return numberFormat.format(value);
}

export function formatPercent(value: number): string {
  const rounded = Math.round(value * 10) / 10;
  return `${Number.isInteger(rounded) ? rounded : rounded.toFixed(1)}%`;
}

export function formatUpdated(iso: string): string | null {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return null;
  return `${date.toISOString().slice(0, 16).replace('T', ' ')} UTC`;
}

export function share(value: number, total: number): number {
  return total > 0 ? Math.max(0, Math.min(100, (value / total) * 100)) : 0;
}
