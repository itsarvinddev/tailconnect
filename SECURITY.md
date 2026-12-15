# Security Policy

TailConnect is designed from the ground up as a privacy-first, zero-trust remote desktop and Meet application. Security reports are taken seriously and investigated promptly.

## Supported Versions

| Version                         | Supported |
| ------------------------------- | --------- |
| `main` (pre-`v1.0` development) | Yes       |
| `v1.x` (once released)          | Yes       |

## Reporting a Vulnerability

**Please do not report security vulnerabilities through public GitHub issues or pull requests.**

Instead, report vulnerabilities privately via **GitHub Private Vulnerability Reporting** (`Security -> Advisories -> Report a vulnerability` on this repository).

Please include:

1. A clear description of the vulnerability and affected component (e.g., `internal/signaling`, `GuestHandler()`, `internal/files`, `internal/input`, `internal/tailnet`, or `services/stats-worker`).
2. Step-by-step reproduction instructions or a minimal proof-of-concept.
3. Expected impact (e.g., Funnel firewall bypass, unauthorized HID input injection, path traversal, or PII telemetry leakage).

## Response Targets

- **Acknowledgement:** within 48 hours.
- **Triage & severity assessment:** within 5 business days.
- **Coordinated fix & disclosure:** upon verified patch and regression test in `main`.

## Security Design References

- [Security Threat Model & Audit Summary](docs/security-threat-model.md)
- [Privacy-First Telemetry Specification](docs/telemetry.md)
- [Wire Protocol Specification](docs/protocol.md)
