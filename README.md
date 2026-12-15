# TailConnect

Reach your own computer, help someone with their screen, or host a small video meeting. TailConnect runs the meeting service on the host computer. The desktop app combines a Go host, embedded Tailscale, WebRTC and a React dashboard.

[Try the browser demo](https://tailconnect.com/#how-it-works) · [Read the guide](https://tailconnect.com/docs) · [Set up a development build](#running-from-source) · [Contribute](CONTRIBUTING.md)

**Private preview.** Public installers are not available yet. The demo uses sample computers and files. It cannot connect to a real device. If you have a preview package, follow the [installation guide](https://tailconnect.com/docs/getting-started/installation). You can join a browser meeting directly from a host's invitation.

TailConnect was previously called **TailAssist**. Existing profiles retain their settings and device identities. The `tailassist-agent` command, `TAILASSIST_*` variables, package names and some update artifacts keep their original spelling for compatibility.

## Choosing a connection

| What you want to do                                       | Where to start                                                                                                                                                                      |
| --------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Connect two of your computers                             | Sign in to the same Tailscale account on both devices. Choose a computer and select **Connect**. [First connection](https://tailconnect.com/docs/getting-started/first-connection)  |
| Meet people on a private network                          | Create a **Tailnet only** invitation. [Tailnet meetings](https://tailconnect.com/docs/connections/tailnet)                                                                          |
| Invite someone who only has a browser                     | Use a **Public invite** when Tailscale Funnel is available. The guest opens the link and waits for admission. [Guest access](https://tailconnect.com/docs/connections/guest-access) |
| Get help between desktop apps without a Tailscale account | Choose **Ask every time** and share a Tailcat code privately. [Tailcat](https://tailconnect.com/docs/connections/tailcat)                                                           |
| Reach a host over an existing trusted LAN or VPN          | Review the access granted by an opt-in [Direct Network link](https://tailconnect.com/docs/connections/direct-network).                                                              |

Check [which network to use](https://tailconnect.com/docs/connections/choosing-a-network) before sending a link. A personal device link and a meeting invitation can give the recipient very different access.

## During a session

- **Meetings.** On supported desktops the call opens in its own movable, resizable window. Check microphone, camera and sharing status on the dashboard. Choose **Return to call** to bring the window forward. [Meeting controls](https://tailconnect.com/docs/sessions/meetings)
- **Screen sharing.** Keep the presenter's camera visible in a floating window, drag it out of the way or hide it. Shared audio starts on where supported. Use the playback prompt if the browser blocks it. [Sharing a screen](https://tailconnect.com/docs/sessions/screen-sharing)
- **Remote control.** Admit a meeting guest for viewing, then grant or revoke control separately. In full screen, move to the top or bottom edge or tap the picture to reveal controls. [Control and permissions](https://tailconnect.com/docs/sessions/remote-control)
- **Quality.** Start with **Auto**. A preset sets a ceiling. Browser screen capture tops out at 60 fps and a relay can lower the target. Compare the sender and receiver under **More → Stream stats** while the picture is moving. [Quality guide](https://tailconnect.com/docs/sessions/quality)
- **Files.** A browser file picker lets you choose where to save. If the browser download manager handles the file, use that manager to check progress or cancel. [Files and clipboard](https://tailconnect.com/docs/sessions/files-and-clipboard)

For a problem during a call, both participants can choose **Copy diagnostics for AI** in **Stream stats**. Review the text before sending it anywhere. See [stream diagnostics](https://tailconnect.com/docs/sessions/diagnostics) and [troubleshooting](https://tailconnect.com/docs/reference/troubleshooting).

## Preview packages

| Platform                                   | Package formats                                 | What to check                                                                                           |
| ------------------------------------------ | ----------------------------------------------- | ------------------------------------------------------------------------------------------------------- |
| macOS 13 or later, Apple silicon and Intel | Universal DMG and app update archive            | Screen Recording and Accessibility permissions. The Mac shell uses AppKit and WKWebView.                |
| Windows, AMD64 and ARM64                   | Per-user setup EXE or portable ZIP              | WebView2 availability and capture support for the packaged architecture.                                |
| Linux, AMD64 and ARM64                     | DEB for Debian or Ubuntu, or a portable tarball | Media packages and the active Wayland or X11 session. A Chromium app window or browser can host the UI. |

Keep portable builds together. The packaged command-line agent can hand startup to its sibling desktop executable. Check **Settings → Updates** for the installed version. Local, signed and published builds can differ in helper programs, permissions and update availability. See [building packages](https://tailconnect.com/docs/developers/packaging) and [desktop manifests](apps/desktop/build/README.md).

## Running from source

Use the Go version in [go.mod](go.mod) (currently 1.27.4), Bun, Node.js 24 to match CI, GNU Make and Bash. The examples assume a POSIX shell at the repository root. No Tailscale account is needed for this local setup.

In the first terminal, install workspace dependencies and start a development host with its own temporary profile.

```bash
bun install --frozen-lockfile
TAILASSIST_DATA_DIR="$(mktemp -d)" make dev-agent
```

In a second terminal, start the React dashboard.

```bash
make dev-web
```

Open `http://127.0.0.1:5173`. Vite proxies the API and WebSocket to `127.0.0.1:7443`. In this setup the backend root on port 7443 displays **TailConnect Backend Running**. If an installed copy already owns that port, follow the [alternate port example](https://tailconnect.com/docs/developers/local-development).

To run the embedded dashboard, stop the development servers and build the source binaries.

```bash
make build
./bin/tailassist-agent version
TAILASSIST_DATA_DIR="$(mktemp -d)" ./bin/tailassist-agent --dev-local
```

Open `http://127.0.0.1:7443`. The binary now contains the dashboard. Source builds use a development version until packaging supplies a release version. Use a separate persistent data directory for each running host if you want to keep settings between runs.

The source agent defaults to local mode. The desktop launcher normally starts in tailnet mode. Read the [configuration reference](https://tailconnect.com/docs/developers/configuration) and [.env.example](.env.example) for mode selection and limits. The [contributor guide](CONTRIBUTING.md) covers tests and platform-specific checks.

## Website and documentation

The [product site](https://tailconnect.com/) and [TailConnect Docs](https://tailconnect.com/docs) share one static distribution. After installing workspace dependencies, choose the development server for your task.

| Task                                 | Command            | Local URL                    |
| ------------------------------------ | ------------------ | ---------------------------- |
| Product website and interactive demo | `bun run dev:site` | `http://127.0.0.1:5174`      |
| Fumadocs guides, search and Markdown | `bun run dev:docs` | `http://127.0.0.1:3001/docs` |

Edit public guides in [apps/docs/content/docs](apps/docs/content/docs). Follow [Writing and publishing guides](https://tailconnect.com/docs/developers/documentation) for navigation, illustrations and export checks.

```bash
bun run build:site
bun run test:docs
```

The combined build assembles the Vite home page, Next.js documentation, search index, social images, sitemap and Markdown into `apps/site/dist/`. A docs-only build with `bun run build:docs` writes to `apps/docs/out/`. Keep the [server configuration](apps/site/nginx.conf) and generated `.docs-csp.conf` with the tested website. Pushing a commit does not deploy it.

The development site can discover complete package sets under `dist/<version>/`. A production build only includes installers when `TAILASSIST_DOWNLOAD_VERSION` selects a complete set. It verifies the Yuktiv signature on `SHA256SUMS.txt` and checks all ten artifacts against those hashes. For GPL releases, set `VITE_TAILASSIST_SOURCE_URL` to the HTTPS download for that version's reviewed source. Without a selected version the build shows preview availability or a configured public `VITE_TAILASSIST_URL`.

### Release signing

The [release signing guide](docs/release-signing.md) covers Linux package verification, Apple notarization and Windows Authenticode. The updater requires a detached signature for `update-manifest.json`, including on custom feeds. Sign the final packages after platform signing. Development builds and draft releases are for testing.

Yuktiv’s [OpenPGP release key](internal/releasesign/tailconnect-release.asc) has fingerprint `5A30 74A4 E880 12C1 48CE 9AC4 3608 19D7 9500 ADBC`.

### Markdown for AI assistants

Start with the [documentation index](https://tailconnect.com/llms.txt) to find a page. For example, fetch [stream diagnostics in Markdown](https://tailconnect.com/llms.mdx/docs/sessions/diagnostics.md) for a call-quality question. The [developer bundle](https://tailconnect.com/llms.mdx/docs/developers/llms-full.txt) and [complete manual](https://tailconnect.com/llms-full.txt) support wider context and offline use.

These files come from the same public MDX collection as the website. See [Documentation for AI agents](https://tailconnect.com/docs/reference/ai-agents) for the URL pattern, topic bundles and guidance on sharing diagnostics.

## Privacy and storage

Use **Settings → People and privacy → Anonymous usage statistics** to inspect sample reports or turn them off. Reporting defaults to on in tailnet mode and off in local development mode. An installation hash rotates monthly. `DO_NOT_TRACK=1`, `TAILASSIST_NO_TELEMETRY=1` or `--no-telemetry` disables reporting for the process. [Privacy and usage reports](https://tailconnect.com/docs/reference/privacy)

The host reserves a file's full declared size when upload starts. Defaults allow 4 GiB per file, 16 GiB across staged payloads and 8,192 records. Idle transfers expire after one hour and completed temporary copies after 24 hours. Cleanup leaves files saved to user folders intact. Restarting the host can clear staging. See [local storage and retention](https://tailconnect.com/docs/reference/storage) and [storage recovery measurements](docs/benchmarks/2026-12-13/scaling.md#storage-and-recovery).

## Source map

| Area                                                | Source                                                                                                                                      |
| --------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------- |
| Local host, desktop shell and updater               | [agent](apps/agent), [desktop](apps/desktop), [updater helper](apps/updater-helper)                                                         |
| Live user interface, product demo and public manual | [web](apps/web), [site](apps/site), [docs](apps/docs)                                                                                       |
| Shared wire types                                   | [Go](internal/protocol), [TypeScript](packages/protocol)                                                                                    |
| Room lifecycle, media and capture                   | [signaling](internal/signaling), [WebRTC](internal/rtc), [capture](internal/capture)                                                        |
| Connection options                                  | [tailnet](internal/tailnet), [Direct Network](internal/directnet), [Tailcat](internal/tailcatp2p)                                           |
| Platform and storage                                | [display](internal/display), [input](internal/input), [clipboard](internal/clipboard), [files](internal/files), [storage](internal/storage) |
| Optional services                                   | [signaling worker](services/signal-worker), [usage statistics worker](services/stats-worker)                                                |

Read the [application architecture](https://tailconnect.com/docs/developers/architecture) and [protocol guide](https://tailconnect.com/docs/developers/protocol). The repository also contains [architecture notes](docs/architecture.md), [wire reference](docs/protocol.md), [threat model](docs/security-threat-model.md), [usage report specification](docs/telemetry.md) and [roadmap](docs/roadmap.md).

## Measurements and validation

Use the build, device pair and test conditions in each report when interpreting results. Earlier reports use the TailAssist name. They document a particular test run and do not establish performance or release readiness for a later package.

- [Feature audit and release checks](docs/feature-audit-2026-12-11.md) · [Hardware measurements](docs/benchmarks/2026-12-11/report.md) · [Critical paths](docs/benchmarks/2026-12-13/report.md)
- [Viewer queues and transfer load](docs/benchmarks/2026-12-13/scaling.md) · [Recovery and browser saves](docs/benchmarks/2026-12-13/recovery.md) · [Video memory and pacing](docs/benchmarks/2026-12-13/memory.md) · [Two-hour soak](docs/benchmarks/2026-12-13/endurance.md)
- [Device retest](docs/benchmarks/2026-12-13/device-retest.md) · [Native capture and audio](docs/benchmarks/2026-12-13/native-capture.md) · [Installed 0.2.4 apps](docs/benchmarks/2026-12-13/installed-024.md) · [Server and Mac validation](docs/benchmarks/2026-12-13/server-and-mac.md)
- Mac retests for [0.2.5](docs/benchmarks/2026-12-13/mac-025.md), [0.2.6](docs/benchmarks/2026-12-13/mac-026.md) and [0.2.9](docs/benchmarks/2026-12-13/mac-029.md)
- Build notes for [0.2.10–0.2.11](docs/benchmarks/2026-12-14/release-0211.md), [0.2.12](docs/benchmarks/2026-12-14/release-0212.md) and [0.2.13](docs/benchmarks/2026-12-14/release-0213.md)

The [repository notes](docs) also cover platform-specific behavior, including [closed-display recovery](docs/mac-closed-display.md), [Mac locked sessions](docs/mac-locked-session.md), [native Mac support](docs/macos-remote-unlock.md), [Apple Screen Sharing compatibility](docs/mac-remote-unlock.md) and [Linux and Windows session limits](docs/linux-windows-remote-unlock.md). [Optional server monitoring](docs/private-server-monitor.md) is separate from the desktop installers.

[Security policy](SECURITY.md) · [Contributing](CONTRIBUTING.md) · [Code of conduct](CODE_OF_CONDUCT.md)

## Licensing

Copyright 2026 TailAssist Contributors (now TailConnect).

| Material                                                                                                                    | License                                                                                                                                           |
| --------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------- |
| Desktop apps, embedded host, browser client, shared protocol, site and docs software, and other first-party code by default | [GNU GPL version 3 only](LICENSE) (`GPL-3.0-only`)                                                                                                |
| Standalone [signaling](services/signal-worker) and [statistics](services/stats-worker) workers                              | [GNU AGPL version 3 only](services/LICENSE) (`AGPL-3.0-only`)                                                                                     |
| Original documentation prose and diagrams, including this README, the guides and their Markdown exports                     | [Creative Commons Attribution 4.0 International](https://creativecommons.org/licenses/by/4.0/) (`CC-BY-4.0`, [full text](LICENSES/CC-BY-4.0.txt)) |
| TailConnect name, Pointer T logo and official icons                                                                         | [Trademark and artwork policy](TRADEMARKS.md)                                                                                                     |

Code examples follow the license of the component they illustrate. Third-party materials retain their own terms and notices. A release's own license files describe that version. See [contributing](CONTRIBUTING.md#contribution-licenses) for how these terms apply to new work.
