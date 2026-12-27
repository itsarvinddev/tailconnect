# Contributing to TailConnect

TailConnect is open source and in early preview. Start with a small, reproducible user problem and describe what should change. Use the [security policy](SECURITY.md) for private vulnerability reports. All contributors follow the [code of conduct](CODE_OF_CONDUCT.md).

## Set up a checkout

Run commands from the repository root in Bash. Use the Go version declared in [go.mod](go.mod) (currently 1.27.4), Bun, Node.js 24 to match CI and GNU Make. The Go race detector needs a supported native C toolchain with cgo enabled. Packaging has [additional platform requirements](https://tailconnect.com/docs/developers/packaging).

```bash
go version
bun --version
node --version
bun install --frozen-lockfile
```

The workspace lockfile covers the public website, documentation, desktop dashboard, protocol library and workers. Keep intentional dependency changes and the resulting `bun.lock` update together.

## Run the app locally

Start a local Go host in one terminal. The separate temporary profile keeps test rooms and staged files away from the installed desktop profile.

```bash
TAILCONNECT_DATA_DIR="$(mktemp -d)" make dev-agent
```

Start the dashboard in a second terminal.

```bash
make dev-web
```

Open `http://127.0.0.1:5173`. Vite forwards `/api` requests and WebSockets to the agent at `127.0.0.1:7443`. The host is in local mode, so this loop needs no Tailscale account. Use the [local development guide](https://tailconnect.com/docs/developers/local-development) if that port is already occupied.

For a persistent test profile, set `TAILCONNECT_DATA_DIR` to a dedicated directory and reuse it between runs. Give concurrent hosts different profiles and ports. Check [runtime configuration](https://tailconnect.com/docs/developers/configuration) before changing defaults.

## Choose the source and checks

| Change                              | Source                                                                         | Focused check                                                                               |
| ----------------------------------- | ------------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------- |
| Sessions and desktop UI             | [apps/web](apps/web)                                                           | `bun run test:web`                                                                          |
| Room lifecycle, signaling and media | [internal/signaling](internal/signaling), [internal/rtc](internal/rtc)         | `go test -count=1 ./internal/signaling ./internal/rtc`                                      |
| Shared contracts                    | [internal/protocol](internal/protocol), [packages/protocol](packages/protocol) | `go test ./internal/protocol` and `bun --filter @tailassist/protocol typecheck`             |
| Desktop launcher and CLI            | [apps/desktop](apps/desktop), [apps/agent](apps/agent)                         | `go test ./apps/desktop ./apps/agent`                                                       |
| Public product site                 | [apps/site](apps/site)                                                         | `bun run test:site`                                                                         |
| Documentation and AI exports        | [apps/docs](apps/docs)                                                         | `bun run typecheck:docs`, then [verify the combined site](#working-on-the-website-and-docs) |
| Signaling and statistics workers    | [services](services)                                                           | `bun run test:worker`                                                                       |

Add a regression test for each behavioral change. For a wire change, update the Go and TypeScript representations together, including JSON field names, units, optional fields and validation. Check behavior when an older preview client omits the new field. The [architecture guide](https://tailconnect.com/docs/developers/architecture) and [protocol guide](https://tailconnect.com/docs/developers/protocol) trace the main paths.

## Working on the website and docs

The two development servers run independently. Use `bun run dev:site` for the product demo at `http://127.0.0.1:5174` and `bun run dev:docs` for Fumadocs at `http://127.0.0.1:3001/docs`. Both can run without a Go host.

1. Edit the relevant page in [apps/docs/content/docs](apps/docs/content/docs). Use actual app labels and explain how to tell whether the task worked.
2. For a new page, use a lowercase, hyphenated MDX filename and put its stem in the section's `meta.json`. Add a title and one-sentence description in frontmatter. The layout supplies the page title.
3. Use internal links beginning with `/docs/`. For an illustrated workflow, update [flows.ts](apps/docs/lib/flows.ts) so its Markdown explanation stays aligned with the illustration.
4. Keep examples fictional. Leave out personal details, device identifiers, invitation data, private infrastructure and raw logs. Treat the entire public content directory as publishable.
5. Keep engineering notes and dated test results in [docs](docs). Update them when the underlying behavior changes, and preserve the scope of historical measurements.

Verify the assembled site from the repository root after the change.

```bash
bun run typecheck:docs
bun run build:site
bun run test:docs
```

The build combines the Vite landing page and the Next.js static export in `apps/site/dist/`. The tests read that output, so run the build first. A docs-only `bun run build:docs` updates `apps/docs/out/` without assembling the product site.

Check that the new guide appears in navigation, search and the [Markdown index](https://tailconnect.com/llms.txt). Read its standalone Markdown and the surrounding section in the [full manual](https://tailconnect.com/llms-full.txt). Edit the MDX source to correct generated content. For examples, see [Writing and publishing guides](https://tailconnect.com/docs/developers/documentation) and [Documentation for AI agents](https://tailconnect.com/docs/reference/ai-agents).

## Engineering requirements

- Keep the core Go applications buildable with `CGO_ENABLED=0` for Linux AMD64, macOS ARM64 and Windows AMD64. Native helpers and the race detector have separate toolchain requirements.
- Keep public browser routes within `Server.GuestHandler()`. Preserve input permission checks, explicit approval where required, filename validation and file integrity checks. Cover refusals and cancellation as well as success.
- Preserve closed-schema validation and opt-out tests for usage reports. Exclude addresses, hostnames, account names, credentials, invitations, filenames and clipboard contents. Review [privacy and usage reports](https://tailconnect.com/docs/reference/privacy) and the [collector source](services/stats-worker) for changes to the collector.
- Keep compatibility with installed profiles and update packages. Check migration behavior before renaming any `tailassist` identifiers, and look up program files through `internal/appname`, which knows both spellings.

## Contribution licenses

Submit each change under the [license of the component](README.md#licensing) you change. The default for code is GPL-3.0-only. The two standalone workers use AGPL-3.0-only. Documentation prose and original diagrams use CC BY 4.0. A pull request that changes several components can involve several licenses.

You retain your copyright. A contribution alone grants no separate right to distribute your work under proprietary terms. Identify the source and terms of third-party material, check compatibility and retain required notices. For the name and Pointer T artwork, read the [trademark policy](TRADEMARKS.md).

## Before opening a pull request

Format changed code and review the diff. `make fmt` writes across the workspace, so check for unrelated changes. Then run the repository checks.

```bash
make lint
make test
make build
```

`make test` combines Go race tests, TypeScript checks, web and website tests, icon tests and worker tests. For a fresh Go run matching CI, use `go test -count=1 -race ./...`. Run the combined website checks above for site or documentation changes.

For a single command that also checks the assembled site and compiles the embedded applications, run `make check`. The [check script](scripts/check.sh) lists its current coverage. When editing icons, also run `node --test scripts/gen-icons.test.mjs`.

For browser and daemon integration, use an isolated test session. The live test can replace the OS clipboard. The [testing guide](https://tailconnect.com/docs/developers/testing) includes the Linux virtual-display command and a two-device checklist for native changes.

- [ ] Describe the problem, how to reproduce it and the expected result.
- [ ] Include the regression tests, commands run and any checks still outstanding.
- [ ] List operating systems, architectures and installed versions tested. Distinguish cross-compilation from a real device test.
- [ ] Include screenshots for visible changes when useful. Remove personal details before sharing.
- [ ] Update the relevant public guide, protocol types and engineering notes.
- [ ] Keep local profiles, generated builds and private test artifacts out of the change.
