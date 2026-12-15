#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

echo "==> Running Go vet..."
go vet ./...

echo "==> Running Go tests (-race)..."
go test -race ./...

echo "==> Running Biome lint/format check..."
bun run lint

echo "==> Running TypeScript typecheck, web tests & worker tests..."
bun run typecheck
bun run test:web
bun run test:worker
bun run test:site

echo "==> Checking the website and documentation export..."
bun run build:site
bun run test:docs

echo "==> Building web bundle and embedded Go binaries..."
make build

echo "==> All checks passed."
