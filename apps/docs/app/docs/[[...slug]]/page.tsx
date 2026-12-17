import {
  DocsBody,
  DocsDescription,
  DocsPage,
  DocsTitle,
  MarkdownCopyButton,
  ViewOptionsPopover,
} from 'fumadocs-ui/layouts/docs/page';
import { createRelativeLink } from 'fumadocs-ui/mdx';
import type { Metadata } from 'next';
import { notFound } from 'next/navigation';
import { FlowFigure } from '@/components/flow';
import { getMDXComponents } from '@/components/mdx';
import { docsLicense, getPageImageUrl, siteUrl } from '@/lib/shared';
import { source } from '@/lib/source';

export default async function Page(props: PageProps<'/docs/[[...slug]]'>) {
  const params = await props.params;
  const page = source.getPage(params.slug);
  if (!page) notFound();

  const { body: MDX, toc } = await page.data.load();
  const GuideLink = createRelativeLink(source, page);
  const isHome = page.slugs.length === 0;
  const markdownUrl = `/llms.mdx${page.url}.md`;

  return (
    <DocsPage toc={toc} full={page.data.full}>
      <div className={isHome ? 'guide-cover' : undefined}>
        <DocsTitle>{page.data.title}</DocsTitle>
        <DocsDescription className="mt-3 mb-0">{page.data.description}</DocsDescription>
      </div>
      <div className="flex flex-row gap-2 items-center border-b pb-6">
        <MarkdownCopyButton markdownUrl={markdownUrl} />
        <ViewOptionsPopover
          markdownUrl={markdownUrl}
          pageUrl={new URL(markdownUrl, siteUrl).href}
        />
      </div>
      <FlowFigure url={page.url} />
      <DocsBody className={isHome ? 'guide-index' : undefined}>
        <MDX
          components={getMDXComponents({
            // Next.js Link prefetches flight payloads that static /llms files and external Vite routes do not serve.
            a: ({ href, ...props }) =>
              href?.startsWith('/llms') || href?.startsWith(siteUrl) ? (
                <a href={href} {...props} />
              ) : (
                <GuideLink href={href} {...props} />
              ),
          })}
        />
      </DocsBody>
      <p className="mt-6 text-sm text-fd-muted-foreground">
        {docsLicense.attribution} ·{' '}
        <a href={docsLicense.url} rel="license" className="underline underline-offset-4">
          {docsLicense.name}
        </a>
      </p>
    </DocsPage>
  );
}

export async function generateStaticParams() {
  return source.generateParams();
}

export async function generateMetadata(props: PageProps<'/docs/[[...slug]]'>): Promise<Metadata> {
  const params = await props.params;
  const page = source.getPage(params.slug);
  if (!page) notFound();

  return {
    title: page.data.title,
    description: page.data.description,
    alternates: { canonical: page.url, types: { 'text/markdown': `/llms.mdx${page.url}.md` } },
    openGraph: {
      url: page.url,
      title: page.data.title,
      description: page.data.description,
      images: getPageImageUrl(page).url,
    },
  };
}
