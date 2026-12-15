import { llms, loader } from 'fumadocs-core/source';
import { metaSchema, pageSchema } from 'fumadocs-core/source/schema';
import { defineDocs } from 'fumadocs-mdx/macro';
import { describeFlow } from './flows';
import { docsRoute, markdownLicense, siteUrl } from './shared';

const docs = defineDocs({
  dir: 'content/docs',
  docs: {
    schema: pageSchema,
  },
  meta: {
    schema: metaSchema,
  },
});

// See https://fumadocs.dev/docs/headless/source-api for more info
export const source = loader({
  baseUrl: docsRoute,
  source: docs.toFumadocsSource(),
  plugins: [],
});

export const docsLlms = llms(source, {
  section: () => true,
  renderPage: async (page) => {
    const body = await page.data.getText('processed');
    return [
      `# ${page.data.title}`,
      page.data.description,
      `[Read in TailConnect Docs](${siteUrl}${page.url})`,
      describeFlow(page.url),
      body.trim().replace(/\]\(\/(?!\/)/g, `](${siteUrl}/`),
      markdownLicense,
    ]
      .filter(Boolean)
      .join('\n\n');
  },
  renderUrl: (item) => new URL(`/llms.mdx${item.url}`, siteUrl).href,
});
