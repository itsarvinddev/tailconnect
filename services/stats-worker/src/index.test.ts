import { Database } from 'bun:sqlite';
import { describe, expect, test } from 'bun:test';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import type { FetchLike } from './github';
import { handleRequest, handleScheduled } from './index';
import type {
  D1Database,
  D1PreparedStatement,
  D1Result,
  PublicStatsResponse,
  ScheduledController,
  WorkerEnv,
} from './types';

const ADMIN_TOKEN = 'maintainer-secret';

const SCHEMA_SQL = readFileSync(join(import.meta.dir, '..', 'schema.sql'), 'utf-8');

function createSQLiteD1(): { db: D1Database; sqlite: Database } {
  const sqlite = new Database(':memory:');
  sqlite.exec(SCHEMA_SQL);

  const makeStatement = (query: string, params: unknown[] = []): D1PreparedStatement => ({
    bind(...values: unknown[]) {
      return makeStatement(query, values);
    },
    async first<T = Record<string, unknown>>(colName?: string): Promise<T | null> {
      const row = sqlite.query(query).get(...(params as never[])) as Record<string, unknown> | null;
      if (!row) return null;
      if (colName) return (row[colName] as T) ?? null;
      return row as T;
    },
    async run<T = Record<string, unknown>>(): Promise<D1Result<T>> {
      sqlite.query(query).run(...(params as never[]));
      return { results: [], success: true };
    },
    async all<T = Record<string, unknown>>(): Promise<D1Result<T>> {
      const rows = sqlite.query(query).all(...(params as never[])) as T[];
      return { results: rows, success: true };
    },
  });

  const db: D1Database = {
    prepare(query: string) {
      return makeStatement(query);
    },
    async batch<T = Record<string, unknown>>(statements: D1PreparedStatement[]) {
      const results: D1Result<T>[] = [];
      sqlite.transaction(() => {
        for (const stmt of statements) {
          void stmt.run<T>();
          results.push({ results: [], success: true });
        }
      })();
      return results;
    },
  };

  return { db, sqlite };
}

const HASH_A = 'a'.repeat(64);
const HASH_B = 'b'.repeat(64);
const HASH_C = 'c'.repeat(64);
const FIXED_NOW = new Date('2026-12-09T12:00:00Z');

describe('stats-worker POST /v1/event & GET /public-stats.json', () => {
  test('accepts heartbeats idempotently and computes DAU/MAU + OS breakdown', async () => {
    const { db } = createSQLiteD1();
    const env: WorkerEnv = { DB: db, GITHUB_REPO: 'itsarvinddev/tailconnect', ADMIN_TOKEN };
    const opts = { now: () => FIXED_NOW };

    const postEvent = (body: unknown, headers: Record<string, string> = {}) =>
      handleRequest(
        new Request('https://stats.tailconnect.com/v1/event', {
          method: 'POST',
          headers: {
            'Content-Type': 'application/json',
            'CF-Connecting-IP': '203.0.113.42',
            'X-Forwarded-For': '203.0.113.42',
            ...headers,
          },
          body: JSON.stringify(body),
        }),
        env,
        undefined,
        opts,
      );

    const r1 = await postEvent({
      schema_version: 1,
      type: 'heartbeat',
      install_hash: HASH_A,
      os: 'linux',
      arch: 'amd64',
      app_version: '0.1.0',
      day: '2026-12-09',
    });
    expect(r1.status).toBe(202);

    const r2 = await postEvent({
      schema_version: 1,
      type: 'heartbeat',
      install_hash: HASH_A,
      os: 'linux',
      arch: 'amd64',
      app_version: '0.1.0',
      day: '2026-12-09',
    });
    expect(r2.status).toBe(202);

    const r3 = await postEvent({
      schema_version: 1,
      type: 'heartbeat',
      install_hash: HASH_B,
      os: 'darwin',
      arch: 'arm64',
      app_version: '0.1.0',
      day: '2026-12-09',
    });
    expect(r3.status).toBe(202);

    const r4 = await postEvent({
      schema_version: 1,
      type: 'heartbeat',
      install_hash: HASH_C,
      os: 'windows',
      arch: 'amd64',
      app_version: '0.1.0',
      day: '2026-12-08',
    });
    expect(r4.status).toBe(202);

    const statsRes = await handleRequest(
      new Request('https://stats.tailconnect.com/public-stats.json'),
      env,
      undefined,
      opts,
    );
    expect(statsRes.status).toBe(200);
    expect(statsRes.headers.get('Cache-Control')).toBe('public, max-age=600');
    expect(statsRes.headers.get('Access-Control-Allow-Origin')).toBe('*');

    const stats = (await statsRes.json()) as PublicStatsResponse;
    expect(stats.installs.dau).toBe(2);
    expect(stats.installs.mau_current_month).toBe(3);
    expect(stats.installs.mau_30d).toBe(3);
    expect(stats.installs.os_breakdown_30d).toEqual({ darwin: 1, windows: 1, linux: 1 });
    expect(stats.privacy.zero_pii).toBe(true);
    expect(stats.privacy.ip_discarded).toBe(true);
  });

  test('aggregates session_end counters and calculates direct_p2p_pct', async () => {
    const { db, sqlite } = createSQLiteD1();
    sqlite.exec(
      "INSERT INTO counters (day, metric, count) VALUES ('2026-10-01', 'session:conn:derp_relay', 40)",
    );
    const env: WorkerEnv = { DB: db, GITHUB_REPO: 'itsarvinddev/tailconnect', ADMIN_TOKEN };
    const opts = { now: () => FIXED_NOW };

    const sessions = [
      {
        mode: 'own_device',
        connection: 'p2p_direct',
        participants_bucket: '2',
        duration_bucket: '5m_30m',
      },
      {
        mode: 'own_device',
        connection: 'p2p_direct',
        participants_bucket: '2',
        duration_bucket: '30m_2h',
      },
      {
        mode: 'meet_guest',
        connection: 'p2p_direct',
        participants_bucket: '2',
        duration_bucket: '5m_30m',
      },
      {
        mode: 'group_meet',
        connection: 'derp_relay',
        participants_bucket: '3_4',
        duration_bucket: '30m_2h',
      },
    ];

    for (const s of sessions) {
      const res = await handleRequest(
        new Request('https://stats.tailconnect.com/v1/event', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            schema_version: 1,
            type: 'session_end',
            install_hash: HASH_A,
            os: 'linux',
            arch: 'amd64',
            app_version: '0.1.0',
            day: '2026-12-09',
            ...s,
          }),
        }),
        env,
        undefined,
        opts,
      );
      expect(res.status).toBe(202);
    }

    const statsRes = await handleRequest(
      new Request('https://stats.tailconnect.com/public-stats.json'),
      env,
      undefined,
      opts,
    );
    const stats = (await statsRes.json()) as PublicStatsResponse;

    expect(stats.sessions.total).toBe(4);
    expect(stats.sessions.last_30d).toBe(4);
    expect(stats.sessions.direct_p2p_pct).toBe(75);
    expect(stats.sessions.by_mode).toEqual({ own_device: 2, meet_guest: 1, group_meet: 1 });
    expect(stats.sessions.by_connection).toEqual({
      p2p_direct: 3,
      derp_relay: 41,
      funnel_fallback: 0,
    });
    expect(stats.sessions.by_participants_bucket['3_4']).toBe(1);
    expect(stats.sessions.by_duration_bucket['5m_30m']).toBe(2);
  });

  test('rejects unknown/PII fields, invalid hashes, invalid dates, and oversized payloads', async () => {
    const { db } = createSQLiteD1();
    const env: WorkerEnv = { DB: db, ADMIN_TOKEN };
    const opts = { now: () => FIXED_NOW };

    const sendRaw = (rawBody: string) =>
      handleRequest(
        new Request('https://stats.tailconnect.com/v1/event', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: rawBody,
        }),
        env,
        undefined,
        opts,
      );

    const withPII = await sendRaw(
      JSON.stringify({
        schema_version: 1,
        type: 'heartbeat',
        install_hash: HASH_A,
        os: 'linux',
        arch: 'amd64',
        app_version: '0.1.0',
        day: '2026-12-09',
        email: 'user@example.com',
      }),
    );
    expect(withPII.status).toBe(400);

    const badHash = await sendRaw(
      JSON.stringify({
        schema_version: 1,
        type: 'heartbeat',
        install_hash: 'laptop-hostname',
        os: 'linux',
        arch: 'amd64',
        app_version: '0.1.0',
        day: '2026-12-09',
      }),
    );
    expect(badHash.status).toBe(400);

    const staleDate = await sendRaw(
      JSON.stringify({
        schema_version: 1,
        type: 'heartbeat',
        install_hash: HASH_A,
        os: 'linux',
        arch: 'amd64',
        app_version: '0.1.0',
        day: '2025-01-01',
      }),
    );
    expect(staleDate.status).toBe(400);

    const oversized = await sendRaw(`{"pad":"${'x'.repeat(5000)}"}`);
    expect(oversized.status).toBe(413);
  });

  test('hourly scheduled sync aggregates GitHub stars, forks, latest tag, and release downloads', async () => {
    const { db } = createSQLiteD1();
    const env: WorkerEnv = { DB: db, GITHUB_REPO: 'itsarvinddev/tailconnect', ADMIN_TOKEN };

    const mockFetch: FetchLike = async (input) => {
      const url = String(input);
      if (url.endsWith('/repos/itsarvinddev/tailconnect')) {
        return new Response(JSON.stringify({ stargazers_count: 412, forks_count: 29 }), {
          status: 200,
        });
      }
      if (url.includes('/releases?per_page=100&page=1')) {
        return new Response(
          JSON.stringify([
            {
              tag_name: 'v1.1.0-rc1',
              draft: true,
              prerelease: true,
              assets: [{ name: 'tailconnect_v1.1.0-rc1_linux_amd64.deb', download_count: 999 }],
            },
            {
              tag_name: 'v1.0.1',
              draft: false,
              prerelease: false,
              published_at: '2026-12-01T00:00:00Z',
              assets: [
                { name: 'tailconnect_v1.0.1_darwin_arm64.dmg', download_count: 350 },
                { name: 'tailconnect_v1.0.1_windows_amd64-setup.exe', download_count: 150 },
                { name: 'BUILD-SHA256SUMS', download_count: 75 },
                { name: 'update-manifest.json', download_count: 4000 },
              ],
            },
            {
              tag_name: 'v1.0.0',
              draft: false,
              prerelease: false,
              published_at: '2026-11-01T00:00:00Z',
              assets: [{ name: 'tailconnect_v1.0.0_linux_amd64.tar.gz', download_count: 1200 }],
            },
          ]),
          { status: 200 },
        );
      }
      return new Response('not found', { status: 404 });
    };

    const controller: ScheduledController = {
      cron: '0 * * * *',
      scheduledTime: FIXED_NOW.getTime(),
      noRetry() {},
    };

    await handleScheduled(controller, env, { fetchImpl: mockFetch, now: () => FIXED_NOW });

    const statsRes = await handleRequest(
      new Request('https://stats.tailconnect.com/public-stats.json'),
      env,
      undefined,
      {
        now: () => FIXED_NOW,
      },
    );
    const stats = (await statsRes.json()) as PublicStatsResponse;

    expect(stats.github.stars).toBe(412);
    expect(stats.github.forks).toBe(29);
    expect(stats.github.latest_version).toBe('v1.0.1');
    expect(stats.github.total_release_downloads).toBe(1700);
    expect(stats.github.total_downloads).toBe(1700);
    expect(stats.github.synced_at).toBe(FIXED_NOW.toISOString());
    expect(stats.downloads.total).toBe(1700);
    expect(stats.downloads.last_30d).toBeNull();
    expect(stats.downloads.by_os).toEqual({ macos: 350, windows: 150, linux: 1200 });
    expect(stats.downloads.by_format.dmg).toBe(350);
    expect(stats.downloads.by_format.setup_exe).toBe(150);
    expect(stats.downloads.by_format.tar_gz).toBe(1200);
    expect(stats.downloads.by_release).toEqual([
      { tag: 'v1.0.1', downloads: 500 },
      { tag: 'v1.0.0', downloads: 1200 },
    ]);
    expect(stats.downloads.update_checks).toBe(4000);

    const downloadsBadge = await handleRequest(
      new Request('https://stats.tailconnect.com/badge/downloads.json'),
      env,
      undefined,
      { now: () => FIXED_NOW },
    );
    expect(downloadsBadge.status).toBe(200);
    expect(downloadsBadge.headers.get('Cache-Control')).toBe('public, max-age=600');
    expect(await downloadsBadge.json()).toEqual({
      schemaVersion: 1,
      label: 'downloads',
      message: '1.7k',
      color: '6366f1',
    });

    const starsBadge = await handleRequest(
      new Request('https://stats.tailconnect.com/badge/stars.json'),
      env,
      undefined,
      { now: () => FIXED_NOW },
    );
    expect(await starsBadge.json()).toEqual({
      schemaVersion: 1,
      label: 'stars',
      message: '412',
      color: 'f59e0b',
    });

    const versionBadge = await handleRequest(
      new Request('https://stats.tailconnect.com/badge/version.json'),
      env,
      undefined,
      { now: () => FIXED_NOW },
    );
    expect(await versionBadge.json()).toEqual({
      schemaVersion: 1,
      label: 'release',
      message: 'v1.0.1',
      color: '3b82f6',
    });

    const forksBadge = await handleRequest(
      new Request('https://stats.tailconnect.com/badge/forks.json'),
      env,
      undefined,
      { now: () => FIXED_NOW },
    );
    expect(await forksBadge.json()).toEqual({
      schemaVersion: 1,
      label: 'forks',
      message: '29',
      color: '64748b',
    });

    const nodesBadge = await handleRequest(
      new Request('https://stats.tailconnect.com/badge/nodes.json'),
      env,
      undefined,
      { now: () => FIXED_NOW },
    );
    expect(await nodesBadge.json()).toEqual({
      schemaVersion: 1,
      label: 'active nodes (30d)',
      message: '0',
      color: '2563eb',
    });

    const unknownBadge = await handleRequest(
      new Request('https://stats.tailconnect.com/badge/unknown.json'),
      env,
      undefined,
      { now: () => FIXED_NOW },
    );
    expect(unknownBadge.status).toBe(404);
  });

  test('enforces zero-PII schema columns and never reads IP or geo request metadata', async () => {
    const { db, sqlite } = createSQLiteD1();
    const expectedColumns: Record<string, string[]> = {
      active_installs: ['day', 'month', 'install_hash', 'os', 'arch', 'app_version'],
      counters: ['day', 'metric', 'count'],
      github_snapshot: [
        'id',
        'repo',
        'stars',
        'forks',
        'latest_version',
        'total_release_downloads',
        'package_downloads_json',
        'synced_at',
      ],
      crash_groups: [
        'fingerprint',
        'component',
        'kind',
        'error_class',
        'frames_json',
        'first_seen_day',
        'last_seen_day',
      ],
      crash_daily: ['day', 'fingerprint', 'app_version', 'os', 'arch', 'count'],
      crash_installs: ['day', 'install_hash'],
      release_assets: ['release_tag', 'asset', 'published_at', 'downloads'],
      download_daily: ['day', 'total'],
      site_counters: ['day', 'metric', 'count'],
    };
    const tables = sqlite
      .query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
      .all() as Array<{ name: string }>;
    expect(tables.map((t) => t.name).sort()).toEqual(Object.keys(expectedColumns).sort());
    for (const [table, allowed] of Object.entries(expectedColumns)) {
      const cols = sqlite.query(`PRAGMA table_info(${table})`).all() as Array<{ name: string }>;
      expect(cols.map((c) => c.name)).toEqual(allowed);
    }

    const req = new Request('https://stats.tailconnect.com/v1/event', {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        'CF-Connecting-IP': '203.0.113.42',
        'X-Forwarded-For': '203.0.113.42',
      },
      body: JSON.stringify({
        schema_version: 1,
        type: 'heartbeat',
        install_hash: HASH_A,
        os: 'linux',
        arch: 'amd64',
        app_version: '0.1.0',
        day: '2026-12-09',
      }),
    });
    const origGet = req.headers.get.bind(req.headers);
    req.headers.get = (name: string) => {
      if (/^(cf-connecting-ip|x-forwarded-for|x-real-ip)$/i.test(name)) {
        throw new Error(`forbidden PII header read: ${name}`);
      }
      return origGet(name);
    };
    Object.defineProperty(req, 'cf', {
      get() {
        throw new Error('forbidden request.cf geo metadata read');
      },
    });

    const res = await handleRequest(req, { DB: db }, undefined, { now: () => FIXED_NOW });
    expect(res.status).toBe(202);
  });

  test('stores crash reports, reports crash-free installs and serves the admin report', async () => {
    const { db } = createSQLiteD1();
    const env: WorkerEnv = { DB: db, ADMIN_TOKEN };
    const opts = { now: () => FIXED_NOW };
    const post = (body: unknown) =>
      handleRequest(
        new Request('https://stats.tailconnect.com/v1/event', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(body),
        }),
        env,
        undefined,
        opts,
      );
    const base = { schema_version: 1, os: 'linux', arch: 'amd64', day: '2026-12-09' };
    for (const hash of [HASH_A, HASH_B, HASH_C]) {
      expect(
        (await post({ ...base, type: 'heartbeat', install_hash: hash, app_version: '0.3.0' }))
          .status,
      ).toBe(202);
    }
    expect(
      (
        await post({
          ...base,
          type: 'heartbeat',
          install_hash: 'd'.repeat(64),
          app_version: '0.2.0',
        })
      ).status,
    ).toBe(202);

    const crash = {
      ...base,
      type: 'crash',
      install_hash: HASH_A,
      app_version: '0.3.0',
      component: 'agent',
      kind: 'panic',
      error_class: 'runtime error: index out of range N with length N',
      fingerprint: '0123456789abcdef',
      frames: [
        'github.com/itsarvinddev/tailconnect/internal/rtc.(*Manager).Close@github.com/itsarvinddev/tailconnect/internal/rtc/manager.go:123',
        'main.main@github.com/itsarvinddev/tailconnect/apps/agent/main.go:88',
      ],
    };
    expect((await post(crash)).status).toBe(202);
    expect((await post(crash)).status).toBe(202);
    expect(
      (
        await post({
          ...crash,
          component: 'web',
          kind: 'js_error',
          error_class: 'TypeError',
          fingerprint: 'fedcba9876543210',
          frames: ['?@index-B2x9k.js:1:4567', 'onClick@index-B2x9k.js:1:99'],
        })
      ).status,
    ).toBe(202);
    expect((await post({ ...crash, frames: ['has space@x.go:1'] })).status).toBe(400);
    expect((await post({ ...crash, error_class: 'panic: "secret text"' })).status).toBe(400);
    expect((await post({ ...crash, message: 'user data' })).status).toBe(400);
    expect((await post({ ...crash, frames: Array(17).fill('a@b.go:1') })).status).toBe(400);

    const stats = (await (
      await handleRequest(
        new Request('https://stats.tailconnect.com/public-stats.json'),
        env,
        undefined,
        opts,
      )
    ).json()) as PublicStatsResponse;
    expect(stats.reliability).toEqual({
      crash_reports_30d: 3,
      installs_with_crash_30d: 1,
      crash_free_installs_pct_30d: 75,
    });
    expect(stats.installs.versions_30d).toEqual([
      { version: '0.3.0', installs: 3 },
      { version: '0.2.0', installs: 1 },
    ]);

    await handleRequest(
      new Request('https://stats.tailconnect.com/v1/site', {
        method: 'POST',
        body: JSON.stringify({ type: 'pageview', path: '/stats', ref: 'news.ycombinator.com' }),
      }),
      env,
      undefined,
      opts,
    );

    const report = (path: string, auth?: string) =>
      handleRequest(
        new Request(`https://stats.tailconnect.com${path}`, {
          headers: auth ? { Authorization: auth } : {},
        }),
        env,
        undefined,
        opts,
      );
    expect((await report('/v1/admin/report')).status).toBe(401);
    expect((await report('/v1/admin/report', 'Bearer wrong')).status).toBe(401);
    const ok = await report('/v1/admin/report?days=7', 'Bearer maintainer-secret');
    expect(ok.status).toBe(200);
    expect(ok.headers.get('Cache-Control')).toBe('no-store');
    const body = (await ok.json()) as {
      since: string;
      crashes: Array<{ fingerprint: string; count: number; versions: Record<string, number> }>;
      site: { pageviews: Record<string, number>; referrers: Record<string, number> };
    };
    expect(body.since).toBe('2026-12-03');
    expect(body.crashes).toHaveLength(2);
    expect(body.crashes[0]?.count).toBe(2);
    expect(body.crashes[0]?.versions).toEqual({ '0.3.0': 2 });
    expect(body.site.pageviews).toEqual({ '/stats': 1 });
    expect(body.site.referrers).toEqual({ 'news.ycombinator.com': 1 });

    const noToken = await handleRequest(
      new Request('https://stats.tailconnect.com/v1/admin/report', {
        headers: { Authorization: 'Bearer ' },
      }),
      { DB: db },
      undefined,
      opts,
    );
    expect(noToken.status).toBe(404);
  });

  test('accepts closed-schema website beacons and rejects anything else', async () => {
    const { db, sqlite } = createSQLiteD1();
    const env: WorkerEnv = { DB: db, ADMIN_TOKEN };
    const send = (body: string) =>
      handleRequest(
        new Request('https://stats.tailconnect.com/v1/site', {
          method: 'POST',
          headers: { 'Content-Type': 'text/plain;charset=UTF-8' },
          body,
        }),
        env,
        undefined,
        { now: () => FIXED_NOW },
      );
    const accepted = [
      { type: 'pageview', path: '/' },
      { type: 'download', asset: 'darwin_arm64.dmg', source: 'quick' },
      { type: 'download', asset: 'windows_amd64-setup.exe', source: 'list' },
      { type: 'download', asset: 'linux_arm64.AppImage', source: 'list' },
    ];
    for (const body of accepted) {
      const res = await send(JSON.stringify(body));
      expect(res.status).toBe(204);
      expect(res.headers.get('Access-Control-Allow-Origin')).toBe('*');
    }
    const rejected = [
      { type: 'pageview', path: '/Docs?x=1' },
      { type: 'pageview', path: '/', ref: 'https://evil.example/path' },
      { type: 'pageview', path: '/', ua: 'Mozilla' },
      { type: 'download', asset: 'darwin_arm64.pkg', source: 'quick' },
      { type: 'download', asset: 'darwin_arm64.dmg', source: 'email' },
      { type: 'click' },
    ];
    for (const body of rejected) {
      expect((await send(JSON.stringify(body))).status).toBe(400);
    }
    expect((await send('not json')).status).toBe(400);
    expect(
      (await send(JSON.stringify({ type: 'pageview', path: `/${'a'.repeat(600)}` }))).status,
    ).toBe(413);
    const rows = sqlite
      .query('SELECT metric, count FROM site_counters ORDER BY metric')
      .all() as Array<{ metric: string; count: number }>;
    expect(rows).toEqual([
      { metric: 'download:darwin_arm64.dmg:quick', count: 1 },
      { metric: 'download:linux_arm64.AppImage:list', count: 1 },
      { metric: 'download:windows_amd64-setup.exe:list', count: 1 },
      { metric: 'view:/', count: 1 },
    ]);
  });

  test('reports downloads over the last 30 days from daily snapshots', async () => {
    const { db } = createSQLiteD1();
    const env: WorkerEnv = { DB: db, GITHUB_REPO: 'itsarvinddev/tailconnect', ADMIN_TOKEN };
    let count = 100;
    const mockFetch: FetchLike = async (input) => {
      const url = String(input);
      if (url.endsWith('/repos/itsarvinddev/tailconnect')) {
        return new Response(JSON.stringify({ stargazers_count: 1, forks_count: 0 }));
      }
      return new Response(
        JSON.stringify([
          {
            tag_name: 'v0.3.0',
            published_at: '2026-10-01T00:00:00Z',
            assets: [{ name: 'tailconnect_v0.3.0_linux_amd64.rpm', download_count: count }],
          },
        ]),
      );
    };
    const controller: ScheduledController = { cron: '0 * * * *', scheduledTime: 0, noRetry() {} };
    const earlier = new Date('2026-11-01T12:00:00Z');
    await handleScheduled(controller, env, { fetchImpl: mockFetch, now: () => earlier });
    count = 340;
    await handleScheduled(controller, env, { fetchImpl: mockFetch, now: () => FIXED_NOW });
    const stats = (await (
      await handleRequest(
        new Request('https://stats.tailconnect.com/public-stats.json'),
        env,
        undefined,
        {
          now: () => FIXED_NOW,
        },
      )
    ).json()) as PublicStatsResponse;
    expect(stats.downloads.total).toBe(340);
    expect(stats.downloads.last_30d).toBe(240);
    expect(stats.downloads.by_format.rpm).toBe(340);
    expect(stats.reliability.crash_free_installs_pct_30d).toBeNull();
  });
});

describe('POST /v1/admin/sync', () => {
  test('runs the GitHub sync for the maintainer and reports failures', async () => {
    const { db, sqlite } = createSQLiteD1();
    const env: WorkerEnv = { DB: db, GITHUB_REPO: 'itsarvinddev/tailconnect', ADMIN_TOKEN };
    const sync = (auth: string | null, fetchImpl: FetchLike) =>
      handleRequest(
        new Request('https://stats.tailconnect.com/v1/admin/sync', {
          method: 'POST',
          headers: auth ? { Authorization: auth } : {},
        }),
        env,
        undefined,
        { now: () => FIXED_NOW, fetchImpl },
      );
    const rateLimited: FetchLike = async () => new Response('limit', { status: 403 });
    const ok: FetchLike = async (url) =>
      String(url).includes('/releases')
        ? new Response('[]', { status: 200 })
        : new Response(JSON.stringify({ stargazers_count: 3, forks_count: 1 }), { status: 200 });

    expect((await sync(null, ok)).status).toBe(401);
    const failed = await sync(`Bearer ${ADMIN_TOKEN}`, rateLimited);
    expect(failed.status).toBe(502);
    expect(await failed.json()).toEqual({
      ok: false,
      error: 'GitHub repo fetch failed: HTTP 403',
    });
    const done = await sync(`Bearer ${ADMIN_TOKEN}`, ok);
    expect(done.status).toBe(200);
    expect(sqlite.query('SELECT stars, forks FROM github_snapshot').get()).toEqual({
      stars: 3,
      forks: 1,
    });
  });
});
