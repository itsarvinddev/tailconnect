// SPDX-License-Identifier: AGPL-3.0-only

import { buildShieldsBadge } from './badges';
import {
  formatUTCDay,
  purgeExpired,
  queryAdminReport,
  queryPublicStats,
  recordCrash,
  recordHeartbeat,
  recordSessionEnd,
  recordSiteEvent,
} from './db';
import { type FetchLike, syncGitHubStats } from './github';
import { validateSiteEvent, validateTelemetryEvent } from './schema';
import type { ExecutionContext, ScheduledController, WorkerEnv } from './types';

const MAX_EVENT_BODY_BYTES = 4096;
const MAX_SITE_BODY_BYTES = 512;
const MAX_REPORT_DAYS = 90;
const DEFAULT_CACHE_TTL_SEC = 600;

export interface HandlerOptions {
  now?: () => Date;
  fetchImpl?: FetchLike;
}

const CORS_HEADERS: Record<string, string> = {
  'Access-Control-Allow-Origin': '*',
  'Access-Control-Allow-Methods': 'GET, POST, OPTIONS',
  'Access-Control-Allow-Headers': 'Content-Type, Authorization',
};

export async function handleRequest(
  request: Request,
  env: WorkerEnv,
  ctx?: ExecutionContext,
  opts: HandlerOptions = {},
): Promise<Response> {
  const url = new URL(request.url);
  const now = opts.now ? opts.now() : new Date();

  if (request.method === 'OPTIONS') {
    return new Response(null, { status: 204, headers: CORS_HEADERS });
  }

  if (request.method === 'GET' && url.pathname === '/health') {
    return jsonResponse({ status: 'ok', service: 'tailassist-stats-worker' }, 200);
  }

  if (request.method === 'POST' && url.pathname === '/v1/event') {
    return handleIngestEvent(request, env, now);
  }

  if (request.method === 'POST' && url.pathname === '/v1/site') {
    return handleSiteEvent(request, env, now);
  }

  if (request.method === 'GET' && url.pathname === '/v1/admin/report') {
    return handleAdminReport(request, env, now, url);
  }

  if (request.method === 'POST' && url.pathname === '/v1/admin/sync') {
    return handleAdminSync(request, env, now, opts.fetchImpl ?? fetch);
  }

  if (request.method === 'GET' && url.pathname === '/public-stats.json') {
    return handlePublicStats(request, env, now, ctx);
  }

  if (
    request.method === 'GET' &&
    url.pathname.startsWith('/badge/') &&
    url.pathname.endsWith('.json')
  ) {
    const metric = url.pathname.slice('/badge/'.length, -'.json'.length);
    return handleBadge(request, env, now, metric, ctx);
  }

  return jsonResponse({ error: 'not found' }, 404);
}

async function handleIngestEvent(request: Request, env: WorkerEnv, now: Date): Promise<Response> {
  const rawBody = await request.text();
  if (new TextEncoder().encode(rawBody).byteLength > MAX_EVENT_BODY_BYTES) {
    return jsonResponse({ error: 'payload exceeds 4096 byte limit' }, 413);
  }

  let parsed: unknown;
  try {
    parsed = JSON.parse(rawBody);
  } catch {
    return jsonResponse({ error: 'invalid JSON body' }, 400);
  }

  const result = validateTelemetryEvent(parsed, now);
  if (!result.ok) {
    return jsonResponse({ error: result.error }, 400);
  }

  const event = result.event;
  if (event.type === 'crash') {
    await recordCrash(env.DB, event);
  } else if (event.type === 'heartbeat') {
    await recordHeartbeat(env.DB, event);
  } else {
    await recordSessionEnd(env.DB, event);
  }

  return jsonResponse({ ok: true }, 202);
}

async function handleSiteEvent(request: Request, env: WorkerEnv, now: Date): Promise<Response> {
  const rawBody = await request.text();
  if (new TextEncoder().encode(rawBody).byteLength > MAX_SITE_BODY_BYTES) {
    return jsonResponse({ error: 'payload too large' }, 413);
  }
  let parsed: unknown;
  try {
    parsed = JSON.parse(rawBody);
  } catch {
    return jsonResponse({ error: 'invalid JSON body' }, 400);
  }
  const result = validateSiteEvent(parsed);
  if (!result.ok) {
    return jsonResponse({ error: result.error }, 400);
  }
  await recordSiteEvent(env.DB, formatUTCDay(now), result.event);
  return new Response(null, { status: 204, headers: CORS_HEADERS });
}

async function rejectUnlessAdmin(request: Request, env: WorkerEnv): Promise<Response | null> {
  const token = env.ADMIN_TOKEN?.trim();
  if (!token) {
    return jsonResponse({ error: 'not found' }, 404);
  }
  const header = request.headers.get('Authorization') ?? '';
  const supplied = header.startsWith('Bearer ') ? header.slice('Bearer '.length).trim() : '';
  if (!(await sameSecret(supplied, token))) {
    return jsonResponse({ error: 'unauthorized' }, 401);
  }
  return null;
}

async function handleAdminSync(
  request: Request,
  env: WorkerEnv,
  now: Date,
  fetchImpl: FetchLike,
): Promise<Response> {
  const rejected = await rejectUnlessAdmin(request, env);
  if (rejected) return rejected;
  try {
    await syncGitHubStats(env, fetchImpl, now);
    return jsonResponse({ ok: true }, 200, { 'Cache-Control': 'no-store' });
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    return jsonResponse({ ok: false, error: message }, 502, { 'Cache-Control': 'no-store' });
  }
}

async function handleAdminReport(
  request: Request,
  env: WorkerEnv,
  now: Date,
  url: URL,
): Promise<Response> {
  const rejected = await rejectUnlessAdmin(request, env);
  if (rejected) return rejected;
  const requested = Number.parseInt(url.searchParams.get('days') ?? '30', 10);
  const days = Number.isFinite(requested) ? Math.min(Math.max(requested, 1), MAX_REPORT_DAYS) : 30;
  const report = await queryAdminReport(env.DB, now, days);
  return jsonResponse(report, 200, { 'Cache-Control': 'no-store' });
}

async function sameSecret(a: string, b: string): Promise<boolean> {
  const enc = new TextEncoder();
  const [da, db] = await Promise.all([
    crypto.subtle.digest('SHA-256', enc.encode(a)),
    crypto.subtle.digest('SHA-256', enc.encode(b)),
  ]);
  const x = new Uint8Array(da);
  const y = new Uint8Array(db);
  let diff = 0;
  for (let i = 0; i < x.length; i++) diff |= (x[i] ?? 0) ^ (y[i] ?? 0);
  return diff === 0;
}

async function handlePublicStats(
  request: Request,
  env: WorkerEnv,
  now: Date,
  ctx?: ExecutionContext,
): Promise<Response> {
  const ttl = parseCacheTTL(env.PUBLIC_STATS_CACHE_TTL);
  const cache = getDefaultEdgeCache();
  const cacheKey = new Request(new URL('/public-stats.json', request.url).toString(), {
    method: 'GET',
  });

  if (cache) {
    const cached = await cache.match(cacheKey);
    if (cached) {
      return cached;
    }
  }

  const repo = env.GITHUB_REPO || 'itsarvinddev/tailconnect';
  const payload = await queryPublicStats(env.DB, now, repo);
  const response = jsonResponse(payload, 200, {
    'Cache-Control': `public, max-age=${ttl}`,
  });

  if (cache && ctx) {
    ctx.waitUntil(cache.put(cacheKey, response.clone()));
  }
  return response;
}

async function handleBadge(
  request: Request,
  env: WorkerEnv,
  now: Date,
  metric: string,
  ctx?: ExecutionContext,
): Promise<Response> {
  const ttl = parseCacheTTL(env.PUBLIC_STATS_CACHE_TTL);
  const cache = getDefaultEdgeCache();
  const cacheKey = new Request(new URL(`/badge/${metric}.json`, request.url).toString(), {
    method: 'GET',
  });

  if (cache) {
    const cached = await cache.match(cacheKey);
    if (cached) {
      return cached;
    }
  }

  const repo = env.GITHUB_REPO || 'itsarvinddev/tailconnect';
  const stats = await queryPublicStats(env.DB, now, repo);
  const badge = buildShieldsBadge(metric, stats);
  if (!badge) {
    return jsonResponse({ error: 'unknown badge metric' }, 404);
  }

  const response = jsonResponse(badge, 200, {
    'Cache-Control': `public, max-age=${ttl}`,
  });

  if (cache && ctx) {
    ctx.waitUntil(cache.put(cacheKey, response.clone()));
  }
  return response;
}

export async function handleScheduled(
  _controller: ScheduledController,
  env: WorkerEnv,
  opts: HandlerOptions = {},
): Promise<void> {
  const now = opts.now ? opts.now() : new Date();
  await purgeExpired(env.DB, now);
  await syncGitHubStats(env, opts.fetchImpl ?? fetch, now);
}

function parseCacheTTL(raw?: string): number {
  const parsed = Number.parseInt(raw ?? '', 10);
  if (Number.isFinite(parsed) && parsed > 0) {
    return parsed;
  }
  return DEFAULT_CACHE_TTL_SEC;
}

interface CloudflareCacheStorage {
  default?: Cache;
}

function getDefaultEdgeCache(): Cache | null {
  const storage = (globalThis as unknown as { caches?: CloudflareCacheStorage }).caches;
  return storage?.default ?? null;
}

function jsonResponse(
  body: unknown,
  status: number,
  extraHeaders: Record<string, string> = {},
): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: {
      'Content-Type': 'application/json; charset=utf-8',
      'X-Content-Type-Options': 'nosniff',
      ...CORS_HEADERS,
      ...extraHeaders,
    },
  });
}

export default {
  fetch(request: Request, env: WorkerEnv, ctx: ExecutionContext): Promise<Response> {
    return handleRequest(request, env, ctx);
  },
  scheduled(controller: ScheduledController, env: WorkerEnv, ctx: ExecutionContext): void {
    ctx.waitUntil(handleScheduled(controller, env));
  },
};
