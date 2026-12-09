// Minimal standard Cloudflare Workers + D1 type contracts so this service
// typechecks cleanly offline and remains 100% compatible with Wrangler runtime.

export interface D1Result<T = Record<string, unknown>> {
  results: T[];
  success: boolean;
  meta?: Record<string, unknown>;
}

export interface D1PreparedStatement {
  bind(...values: unknown[]): D1PreparedStatement;
  first<T = Record<string, unknown>>(colName?: string): Promise<T | null>;
  run<T = Record<string, unknown>>(): Promise<D1Result<T>>;
  all<T = Record<string, unknown>>(): Promise<D1Result<T>>;
}

export interface D1Database {
  prepare(query: string): D1PreparedStatement;
  batch<T = Record<string, unknown>>(statements: D1PreparedStatement[]): Promise<D1Result<T>[]>;
}

export interface ExecutionContext {
  waitUntil(promise: Promise<unknown>): void;
  passThroughOnException(): void;
}

export interface ScheduledController {
  readonly cron: string;
  readonly scheduledTime: number;
  noRetry(): void;
}

export interface WorkerEnv {
  DB: D1Database;
  GITHUB_REPO?: string;
  GITHUB_TOKEN?: string;
  PUBLIC_STATS_CACHE_TTL?: string;
}

export interface GitHubSnapshot {
  repo: string;
  stars: number;
  forks: number;
  latest_version: string;
  total_release_downloads: number;
  package_downloads: Record<string, number>;
  synced_at: string;
}

export interface PublicStatsResponse {
  schema_version: 1;
  generated_at: string;
  privacy: {
    zero_pii: true;
    ip_discarded: true;
    hash_rotation: 'monthly';
    source_repo: string;
  };
  github: {
    repo: string;
    latest_version: string;
    stars: number;
    forks: number;
    total_release_downloads: number;
    package_downloads: Record<string, number>;
    total_downloads: number;
    synced_at: string | null;
  };
  installs: {
    dau: number;
    mau_current_month: number;
    mau_30d: number;
    os_breakdown_30d: {
      darwin: number;
      windows: number;
      linux: number;
    };
  };
  sessions: {
    total: number;
    last_30d: number;
    direct_p2p_pct: number;
    by_mode: {
      own_device: number;
      meet_guest: number;
      group_meet: number;
    };
    by_connection: {
      p2p_direct: number;
      derp_relay: number;
      funnel_fallback: number;
    };
    by_participants_bucket: {
      '2': number;
      '3_4': number;
      '5_6': number;
      '7_plus': number;
    };
    by_duration_bucket: {
      lt_5m: number;
      '5m_30m': number;
      '30m_2h': number;
      gt_2h: number;
    };
  };
}
