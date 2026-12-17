# TailConnect Docs

This workspace serves the public [TailConnect guide](https://tailconnect.com/docs) using Fumadocs MDX, Next.js static export and local search. The Go application's dashboard and the public website have separate builds. No running host or meeting is needed to edit these pages.

The original prose and diagrams in the guides and Markdown exports use [CC BY 4.0](../../LICENSES/CC-BY-4.0.txt). This includes the diagram descriptions in [flows.ts](lib/flows.ts). The documentation software uses [GPL-3.0-only](../../LICENSE). See the [licensing overview](../../README.md#licensing) for examples, third-party material and branding.

## Working locally

Use Node.js 24 and Bun 1.4 from the repository root.

```sh
bun install --frozen-lockfile
bun run dev:docs
```

Open [the local guide](http://127.0.0.1:3001/docs). The product website runs separately with `bun run dev:site` at [port 5174](http://127.0.0.1:5174/). Its development server redirects guide links to port 3001.

## Source map

| To change                                      | Edit                                                                                                                |
| ---------------------------------------------- | ------------------------------------------------------------------------------------------------------------------- |
| Guide text, questions and navigation order     | [content/docs](content/docs) and its section-level `meta.json` files                                                |
| Illustrated steps and their Markdown rendering | [lib/flows.ts](lib/flows.ts) and [components/flow.tsx](components/flow.tsx)                                         |
| Site URLs and page metadata                    | [lib/shared.ts](lib/shared.ts) and [page layout](app/docs/[[...slug]]/page.tsx)                                     |
| Markdown conversion and bundles                | [lib/source.ts](lib/source.ts), [index route](app/llms.txt/route.ts) and [manual route](app/llms-full.txt/route.ts) |
| Branding, local fonts, light and dark colors   | [global styles](app/global.css) and [navigation](lib/layout.shared.tsx)                                             |
| Search experience                              | [search dialog](components/search.tsx) and [static index](app/api/search/route.ts)                                  |
| Site assembly and serving                      | [assembly script](../../scripts/assemble-site.mjs) and [Nginx configuration](../site/nginx.conf)                    |

The page tree, local search, [sitemap](https://tailconnect.com/sitemap.xml), [LLM index](https://tailconnect.com/llms.txt), [full manual](https://tailconnect.com/llms-full.txt), section bundles and individual Markdown files all use the same guide collection. Treat every file in that collection as public. Keep internal records and test reports in the repository's [engineering notes](../../docs/README.md).

Read the [writing guide](content/docs/developers/documentation.mdx) before adding a page. For framework conventions see [Fumadocs for Next.js](https://www.fumadocs.dev/docs/next) and its [LLMs integration](https://www.fumadocs.dev/docs/next/integrations/llms).

## Verifying a release

```sh
bun run typecheck:docs
bun run test:site
bun run build:site
bun run test:docs
```

The docs-only build (`bun run build:docs`) creates `apps/docs/out`. For the public release, the combined build preserves the Vite homepage and copies the selected guide routes into `apps/site/dist`. It also creates an Nginx include containing the hashes of the exact inline scripts on each page. Rebuild after any HTML change.

The tests compare the rendered pages with the navigation, links, heading anchors, page descriptions, search index, social images and machine-readable guides. Also check keyboard search, theme changes, mobile navigation and **Copy Markdown** in a browser.

To check the exact static deployment locally after building the site, run the following from the repository root.

```sh
docker build -t tailconnect-docs-local apps/site
docker run --rm -p 127.0.0.1:8080:8080 tailconnect-docs-local
```

Open [the homepage](http://127.0.0.1:8080/), then follow **Docs**. Test [a nested page](http://127.0.0.1:8080/docs/sessions/quality), [its Markdown](http://127.0.0.1:8080/llms.mdx/docs/sessions/quality.md) and [the full text](http://127.0.0.1:8080/llms-full.txt). Stop the container with Control+C.

The site never contains installers. Leave `TAILASSIST_DOWNLOAD_VERSION` unset to link the GitHub releases page, or set it to a published tag for direct download buttons. Use the website Docker context. Keep application packages, host configuration and repository files outside the public distribution.
