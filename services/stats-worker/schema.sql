-- TailConnect Proof-of-Work Telemetry & Public Stats D1 Schema
--
-- Privacy invariant: NO column in this database stores IP addresses, emails,
-- Tailscale logins, tailnet names, hostnames, room tokens, geo data, or
-- exact event timestamps.

CREATE TABLE IF NOT EXISTS active_installs (
  day TEXT NOT NULL,           -- UTC calendar date: YYYY-MM-DD
  month TEXT NOT NULL,         -- UTC month bucket: YYYY-MM
  install_hash TEXT NOT NULL,  -- 64-char hex SHA-256(local_seed + ":" + YYYY-MM)
  os TEXT NOT NULL CHECK (os IN ('darwin', 'windows', 'linux')),
  arch TEXT NOT NULL CHECK (arch IN ('amd64', 'arm64', '386', 'arm')),
  app_version TEXT NOT NULL,
  PRIMARY KEY (day, install_hash)
);

CREATE INDEX IF NOT EXISTS idx_active_installs_month
  ON active_installs (month, install_hash);

CREATE INDEX IF NOT EXISTS idx_active_installs_day_os
  ON active_installs (day, os);

CREATE TABLE IF NOT EXISTS counters (
  day TEXT NOT NULL,           -- UTC calendar date: YYYY-MM-DD
  metric TEXT NOT NULL,        -- closed enum metric key (e.g. session:conn:p2p_direct)
  count INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (day, metric)
);

CREATE INDEX IF NOT EXISTS idx_counters_metric_day
  ON counters (metric, day);

CREATE TABLE IF NOT EXISTS github_snapshot (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  repo TEXT NOT NULL,
  stars INTEGER NOT NULL DEFAULT 0,
  forks INTEGER NOT NULL DEFAULT 0,
  latest_version TEXT NOT NULL DEFAULT '',
  total_release_downloads INTEGER NOT NULL DEFAULT 0,
  package_downloads_json TEXT NOT NULL DEFAULT '{}',
  synced_at TEXT NOT NULL
);
