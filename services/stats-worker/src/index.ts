// SPDX-License-Identifier: AGPL-3.0-only

import { buildShieldsBadge } from './badges';
import { queryPublicStats, recordHeartbeat, recordSessionEnd } from './db';
import { type FetchLike, syncGitHubStats } from './github';
import { validateTelemetryEvent } from './schema';
import type { ExecutionContext, ScheduledController, WorkerEnv } from './types';

const MAX_EVENT_BODY_BYTES = 2048;
const DEFAULT_CACHE_TTL_SEC = 600;

export interface HandlerOptions {
  now?: () => Date;
  fetchImpl?: FetchLike;
}

const CORS_HEADERS: Record<string, string> = {
  'Access-Control-Allow-Origin': '*',
  'Access-Control-Allow-Methods': 'GET, POST, OPTIONS',
  'Access-Control-Allow-Headers': 'Content-Type',
};

/**
 * Handles incoming HTTP requests.
 * Privacy invariant: Sender IP headers (CF-Connecting-IP, X-Forwarded-For) and
 * request.cf geo metadata are NEVER read, logged, or persisted.
 */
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
    return jsonResponse({ error: 'payload exceeds 2048 byte limit' }, 413);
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

  if (result.event.type === 'heartbeat') {
    await recordHeartbeat(env.DB, result.event);
  } else {
    await recordSessionEnd(env.DB, result.event);
  }

  return jsonResponse({ ok: true }, 202);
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
