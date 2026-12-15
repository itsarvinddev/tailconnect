import { markdownLicense, siteUrl } from '@/lib/shared';
import { docsLlms } from '@/lib/source';

export const revalidate = false;

export async function GET() {
  const index = await docsLlms.serve('/llms.txt');
  if (!index) throw new Error('Missing documentation index');
  const [title, summary, ...topics] = (await index.text()).split('\n\n');
  return new Response(
    [
      title,
      summary,
      'Use the individual Markdown links for a single question. Section links collect the guides for one subject.',
      ...topics,
      '## Complete documentation',
      `- [All TailConnect guides](${siteUrl}/llms-full.txt)\n- [Browse the website](${siteUrl}/docs)`,
      markdownLicense,
    ].join('\n\n'),
    { headers: index.headers },
  );
}
