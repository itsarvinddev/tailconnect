## Summary

- What does this pull request change and why?

## Verification

- [ ] `make fmt`
- [ ] `./scripts/check.sh` (`go vet`, `go test -race`, Biome, TypeScript typecheck, `stats-worker` tests, embedded builds)
- [ ] Cross-builds pass with `CGO_ENABLED=0` (`linux/amd64`, `darwin/arm64`, `windows/amd64`)

## Security & Privacy Checklist

- [ ] No host-only routes exposed on `Server.GuestHandler()` (public Funnel)
- [ ] No PII added to `internal/telemetry`, `services/stats-worker`, or logs
- [ ] Wire changes stay synced between `internal/protocol` and `packages/protocol`
- [ ] I have the right to contribute each change under its component's license and have kept required third-party notices.
