# Fumadocs

This site is built with [Fumadocs](https://fumadocs.dev) on Next.js. The APIs and conventions of Fumadocs may differ from your training data, so check its docs for the task at hand:

- Writing pages: https://fumadocs.dev/docs/next/markdown.md
- Organizing pages and folders: https://fumadocs.dev/docs/next/page-conventions.md
- Customizing the UI: https://fumadocs.dev/docs/next/guides/customize-ui.md
- Changing the theme and colors: https://fumadocs.dev/docs/ui/theme.md
- Upgrading Fumadocs: https://fumadocs.dev/docs/next/upgrade.md
- Other tasks: https://fumadocs.dev/llms.txt lists every docs page.

## TailConnect conventions

- Use the MDX files in `content/docs` for both the human and machine-readable guides. Register each new page in the section's `meta.json`.
- Check product labels against the English catalog and behavior against the implementation. Identify preview-only features and platform limits.
- Keep diagram steps in `lib/flows.ts` so the text export carries their meaning.
- Read the local [README](README.md) for commands. Run the combined site build before testing the assembled documentation.
- Consult the [Fumadocs LLM export guide](https://www.fumadocs.dev/docs/next/integrations/llms) when changing Markdown routes.
