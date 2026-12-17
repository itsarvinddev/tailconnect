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
    const env: WorkerEnv = { DB: db, GITHUB_REPO: 'itsarvinddev/tailconnect' };
    const opts = { now: () => FIXED_NOW };

    const postEvent = (body: unknown, headers: Record<string, string> = {}) =>
      handleRequest(
        new Request('https://stats.tailassist.dev/v1/event', {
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
      new Request('https://stats.tailassist.dev/public-stats.json'),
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
    const { db } = createSQLiteD1();
    const env: WorkerEnv = { DB: db, GITHUB_REPO: 'itsarvinddev/tailconnect' };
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
        new Request('https://stats.tailassist.dev/v1/event', {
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
      new Request('https://stats.tailassist.dev/public-stats.json'),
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
      derp_relay: 1,
      funnel_fallback: 0,
    });
    expect(stats.sessions.by_participants_bucket['3_4']).toBe(1);
    expect(stats.sessions.by_duration_bucket['5m_30m']).toBe(2);
  });

  test('rejects unknown/PII fields, invalid hashes, invalid dates, and oversized payloads', async () => {
    const { db } = createSQLiteD1();
    const env: WorkerEnv = { DB: db };
    const opts = { now: () => FIXED_NOW };

    const sendRaw = (rawBody: string) =>
      handleRequest(
        new Request('https://stats.tailassist.dev/v1/event', {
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

    const oversized = await sendRaw(`{"pad":"${'x'.repeat(3000)}"}`);
    expect(oversized.status).toBe(413);
  });

  test('hourly scheduled sync aggregates GitHub stars, forks, latest tag, and release downloads', async () => {
    const { db } = createSQLiteD1();
    const env: WorkerEnv = { DB: db, GITHUB_REPO: 'itsarvinddev/tailconnect' };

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
              assets: [{ download_count: 999 }],
            },
            {
              tag_name: 'v1.0.1',
              draft: false,
              prerelease: false,
              assets: [{ download_count: 350 }, { download_count: 150 }],
            },
            {
              tag_name: 'v1.0.0',
              draft: false,
              prerelease: false,
              assets: [{ download_count: 1200 }],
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
      new Request('https://stats.tailassist.dev/public-stats.json'),
      env,
      undefined,
      { now: () => FIXED_NOW },
    );
    const stats = (await statsRes.json()) as PublicStatsResponse;

    expect(stats.github.stars).toBe(412);
    expect(stats.github.forks).toBe(29);
    expect(stats.github.latest_version).toBe('v1.0.1');
    expect(stats.github.total_release_downloads).toBe(1700);
    expect(stats.github.total_downloads).toBe(1700);
    expect(stats.github.synced_at).toBe(FIXED_NOW.toISOString());

    const downloadsBadge = await handleRequest(
      new Request('https://stats.tailassist.dev/badge/downloads.json'),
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
      new Request('https://stats.tailassist.dev/badge/stars.json'),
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
      new Request('https://stats.tailassist.dev/badge/version.json'),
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

    const nodesBadge = await handleRequest(
      new Request('https://stats.tailassist.dev/badge/nodes.json'),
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
      new Request('https://stats.tailassist.dev/badge/unknown.json'),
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
    };
    const tables = sqlite
      .query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
      .all() as Array<{ name: string }>;
    expect(tables.map((t) => t.name).sort()).toEqual(Object.keys(expectedColumns).sort());
    for (const [table, allowed] of Object.entries(expectedColumns)) {
      const cols = sqlite.query(`PRAGMA table_info(${table})`).all() as Array<{ name: string }>;
      expect(cols.map((c) => c.name)).toEqual(allowed);
    }

    const req = new Request('https://stats.tailassist.dev/v1/event', {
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
});
