#!/usr/bin/env bash
set -euo pipefail

# TailConnect Cloudflare stats-worker preflight & deployment helper.
# Usage:
#   ./scripts/deploy-stats-worker.sh --dry-run   # Validate tests, types, and config without deploying
#   ./scripts/deploy-stats-worker.sh             # Run checks, migrate D1 schema, and deploy to Cloudflare

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
WORKER_DIR="${ROOT_DIR}/services/stats-worker"
WRANGLER_TOML="${WORKER_DIR}/wrangler.toml"
DRY_RUN=0

for arg in "$@"; do
  case "$arg" in
    --dry-run) DRY_RUN=1 ;;
    -h|--help)
      echo "Usage: $0 [--dry-run]"
      exit 0
      ;;
    *)
      echo "Unknown option: $arg" >&2
      exit 2
      ;;
  esac
done

echo "==> Typechecking & testing @tailassist/stats-worker"
bun --filter @tailassist/stats-worker typecheck
bun --filter @tailassist/stats-worker test

if [[ ! -f "${WORKER_DIR}/schema.sql" ]]; then
  echo "ERROR: missing ${WORKER_DIR}/schema.sql" >&2
  exit 1
fi

if [[ "$DRY_RUN" -eq 1 ]]; then
  echo "==> Dry-run passed: schema.sql, typecheck, and unit tests are green."
  if grep -q '00000000-0000-0000-0000-000000000000' "$WRANGLER_TOML"; then
    echo "NOTE: Replace placeholder database_id in services/stats-worker/wrangler.toml before live deploy:"
    echo "      cd services/stats-worker && wrangler d1 create tailassist-stats"
  fi
  exit 0
fi

if ! command -v wrangler >/dev/null 2>&1; then
  echo "ERROR: wrangler CLI not found. Install via 'bun add -g wrangler' or 'npm i -g wrangler'." >&2
  exit 1
fi

if grep -q '00000000-0000-0000-0000-000000000000' "$WRANGLER_TOML"; then
  echo "ERROR: services/stats-worker/wrangler.toml still has the placeholder database_id." >&2
  echo "Run: cd services/stats-worker && wrangler d1 create tailassist-stats" >&2
  echo "Then paste the returned database_id into wrangler.toml and re-run this script." >&2
  exit 1
fi

cd "$WORKER_DIR"
echo "==> Applying D1 schema migration (remote)"
wrangler d1 execute tailassist-stats --remote --file=./schema.sql

echo "==> Deploying tailassist-stats-worker"
wrangler deploy

echo "==> Deployment complete! Verify endpoints:"
echo "    GET /health"
echo "    GET /public-stats.json"
echo "    GET /badge/{nodes,sessions,p2p,stars,downloads,version}.json"
