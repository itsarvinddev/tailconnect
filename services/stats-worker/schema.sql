CREATE TABLE IF NOT EXISTS active_installs (
  day TEXT NOT NULL,
  month TEXT NOT NULL,
  install_hash TEXT NOT NULL,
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
  day TEXT NOT NULL,
  metric TEXT NOT NULL,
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

CREATE TABLE IF NOT EXISTS crash_groups (
  fingerprint TEXT PRIMARY KEY,
  component TEXT NOT NULL CHECK (component IN ('agent', 'desktop', 'web')),
  kind TEXT NOT NULL CHECK (kind IN ('panic', 'fatal', 'js_error', 'js_rejection')),
  error_class TEXT NOT NULL,
  frames_json TEXT NOT NULL,
  first_seen_day TEXT NOT NULL,
  last_seen_day TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS crash_daily (
  day TEXT NOT NULL,
  fingerprint TEXT NOT NULL,
  app_version TEXT NOT NULL,
  os TEXT NOT NULL CHECK (os IN ('darwin', 'windows', 'linux')),
  arch TEXT NOT NULL CHECK (arch IN ('amd64', 'arm64', '386', 'arm')),
  count INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (day, fingerprint, app_version, os, arch)
);

CREATE TABLE IF NOT EXISTS crash_installs (
  day TEXT NOT NULL,
  install_hash TEXT NOT NULL,
  PRIMARY KEY (day, install_hash)
);

CREATE TABLE IF NOT EXISTS release_assets (
  release_tag TEXT NOT NULL,
  asset TEXT NOT NULL,
  published_at TEXT NOT NULL,
  downloads INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (release_tag, asset)
);

CREATE TABLE IF NOT EXISTS download_daily (
  day TEXT PRIMARY KEY,
  total INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS site_counters (
  day TEXT NOT NULL,
  metric TEXT NOT NULL,
  count INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (day, metric)
);
