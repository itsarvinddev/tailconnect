# Contributing to TailConnect

Thank you for your interest in contributing to **TailConnect**!

## Development Prerequisites

- **Go** (`>= 1.24`, see `go.mod`)
- **Bun** (`>= 1.2`)
- **GNU Make**

## Local Setup & Verification

```bash
# Install JavaScript/TypeScript workspace dependencies
bun install

# Run formatting, Go vet, race tests, Biome lint, TypeScript typecheck,
# Cloudflare stats-worker tests, Vite build, and embedded Go builds
./scripts/check.sh
```

Run the local host dashboard without needing a live Tailscale account:

```bash
make dev-agent   # Terminal 1: Go backend on 127.0.0.1:7443
make dev-web     # Terminal 2: Vite HMR frontend on 127.0.0.1:5173
```

## Engineering & License Standards

1. **Zero-CGO Portability:** Core packages under `internal/*`, `apps/agent`, and `apps/desktop` must build cleanly with `CGO_ENABLED=0` across `linux/amd64`, `darwin/arm64`, and `windows/amd64`.
2. **Privacy-First Invariants:** Never add telemetry fields containing IPs, hostnames, Tailscale logins, room tokens, filenames, or clipboard payloads. Any change to `internal/telemetry` or `services/stats-worker` must preserve strict closed-schema validation and `DO_NOT_TRACK=1` opt-out tests.
3. **Security Guardrails:**
   - Public Funnel routes MUST remain isolated inside `Server.GuestHandler()`.
   - Remote HID events MUST remain gated behind `input.PermissionGuard`.
   - File transfers MUST remain sandboxed through `files.SanitizeFileName` + explicit approval + SHA-256 verification.
4. **Clean-Room Licensing:** All contributions are licensed under the **Apache License 2.0** (`LICENSE`). Do not copy or port code from copyleft (`GPL`/`AGPL`) projects.
5. **Testing:** Every behavioral change must include unit or integration tests that pass under `go test -count=1 -race ./...` (and `bun run test:worker` for Worker changes).

## Pull Request Checklist

- [ ] `make fmt` and `./scripts/check.sh` pass cleanly with zero warnings
- [ ] New or modified wire contracts stay synchronized between `internal/protocol` and `packages/protocol`
- [ ] Relevant documentation in `docs/` is updated
