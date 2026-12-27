import { expect, test } from 'bun:test';
import { renderToStaticMarkup } from 'react-dom/server';
import { statsFeedUrl } from './src/config';
import { parsePublicCounts } from './src/publicStats';
import { RepoStats, UsageCounts } from './src/RepoStats';
import { StatsPage } from './src/StatsPage';
import { formatPercent, formatUpdated, parseStats } from './src/stats';

const feed = {
  schema_version: 1,
  generated_at: '2026-12-18T09:30:12.000Z',
  github: { latest_version: 'v0.2.21', stars: 42, total_downloads: 9 },
  installs: {
    mau_30d: 120,
    os_breakdown_30d: { darwin: 70, windows: 30, linux: 20 },
    versions_30d: [
      { version: '0.2.20', installs: 30 },
      { version: '0.2.21', installs: 90 },
    ],
  },
  downloads: {
    total: 1500,
    last_30d: null,
    by_os: { macos: 900, windows: 400, linux: 200 },
    by_format: { dmg: 900, zip: 0, setup_exe: 400, deb: 200 },
  },
  sessions: {
    total: 80,
    last_30d: 60,
    direct_p2p_pct: 75,
    by_connection: { p2p_direct: 6, derp_relay: 2, funnel_fallback: 0 },
  },
  reliability: { crash_free_installs_pct_30d: null },
};

test('the feed is read from a single HTTPS constant', () => {
  expect(statsFeedUrl).toBe('https://stats.tailconnect.com/public-stats.json');
});

test('the feed is turned into labelled, sorted figures', () => {
  const view = parseStats(feed);
  expect(view?.downloads?.total).toBe(1500);
  expect(view?.downloads?.last30d).toBeNull();
  expect(view?.downloads?.byOs.map((s) => s.label)).toEqual(['macOS', 'Windows', 'Linux']);
  expect(view?.downloads?.byFormat.map((s) => s.label)).toEqual([
    'DMG',
    'Windows installer',
    'DEB',
  ]);
  expect(view?.installs?.byOs[0]).toEqual({ label: 'macOS', value: 70 });
  expect(view?.installs?.versions.map((s) => s.label)).toEqual(['0.2.21', '0.2.20']);
  expect(view?.sessions).toEqual({ last30d: 60, directPct: 75 });
  expect(view?.crashFreePct).toBeNull();
  expect(view?.latestRelease).toBe('v0.2.21');
});

test('missing or malformed fields become nulls rather than invented numbers', () => {
  expect(parseStats(null)).toBeNull();
  expect(parseStats([])).toBeNull();
  const bare = parseStats({
    generated_at: 5,
    downloads: { total: -1 },
    installs: { mau_30d: 'x' },
  });
  expect(bare?.updated).toBeNull();
  expect(bare?.downloads).toBeNull();
  expect(bare?.installs).toBeNull();
  expect(bare?.sessions).toBeNull();
  expect(bare?.stars).toBeNull();
});

test('a feed without the newer download fields falls back to the GitHub total', () => {
  const view = parseStats({ github: { total_downloads: 12 } });
  expect(view?.downloads).toEqual({ total: 12, last30d: null, byOs: [], byFormat: [] });
});

test('the direct rate is hidden until a session has been reported', () => {
  const none = parseStats({
    sessions: {
      last_30d: 0,
      direct_p2p_pct: 0,
      by_connection: { p2p_direct: 0, derp_relay: 0, funnel_fallback: 0 },
    },
  });
  expect(none?.sessions).toEqual({ last30d: 0, directPct: null });
});

test('numbers and dates are formatted plainly', () => {
  expect(formatPercent(75)).toBe('75%');
  expect(formatPercent(99.94)).toBe('99.9%');
  expect(formatUpdated('2026-12-18T09:30:12.000Z')).toBe('2026-12-18 09:30 UTC');
  expect(formatUpdated('yesterday')).toBeNull();
});

test('the pre-rendered page has its structure and copy but no figures', () => {
  const html = renderToStaticMarkup(<StatsPage downloadVersion="v0.2.21" />);
  expect(html.match(/<h1[ >]/g)).toHaveLength(1);
  for (const heading of [
    'TailConnect in numbers',
    'Downloads',
    'Active installs',
    'Sessions and reliability',
    'How we count',
  ]) {
    expect(html).toContain(heading);
  }
  for (const label of [
    'Total downloads',
    'Active installs, last 30 days',
    'Sessions, last 30 days',
    'Direct peer-to-peer',
    'Latest release',
    'GitHub stars',
  ]) {
    expect(html).toContain(label);
  }
  expect(html).toContain('Loading');
  expect(html).not.toContain('Downloads, last 30 days');
  expect(html).not.toContain('Crash-free installs');
  expect(html).toContain('DO_NOT_TRACK=1');
  expect(html).toContain('TAILCONNECT_NO_TELEMETRY=1');
  expect(html).toContain(
    'href="https://github.com/itsarvinddev/tailconnect/tree/main/services/stats-worker"',
  );
  expect(html).toContain('href="https://tailconnect.com/docs/reference/privacy"');
  expect(html).toContain('href="/stats"');
  expect(html).toContain('href="/#get"');
  expect(html.match(/aria-label="TailConnect home"/g)).toHaveLength(2);
  expect(html).not.toMatch(/\b\d{1,3}(,\d{3})+\b/);
});

test('public counts keep only real, positive numbers', () => {
  expect(parsePublicCounts(feed)).toEqual({ stars: 42, forks: 0, downloads: 1500, sessions: 80 });
  expect(parsePublicCounts({ github: { stars: -3, forks: 'x' } })).toEqual({
    stars: 0,
    forks: 0,
    downloads: 0,
    sessions: 0,
  });
  expect(parsePublicCounts(null)).toBeNull();
  expect(parsePublicCounts([])).toBeNull();
});

test('the GitHub link and usage line render no number before the feed loads', () => {
  const header = renderToStaticMarkup(<RepoStats />);
  expect(header).toContain('href="https://github.com/itsarvinddev/tailconnect"');
  expect(header).toContain('GitHub');
  expect(header).not.toContain('repo-count');
  expect(renderToStaticMarkup(<UsageCounts />)).toBe('');
});
