import { siteUrl } from '@/lib/shared';
import { docsLlms } from '@/lib/source';

export const revalidate = false;

export async function GET() {
  const text = await docsLlms.full();
  return new Response(
    [
      '# TailConnect documentation',
      'Public guides for TailConnect, a free and open-source app in early preview. Check the app version and platform before applying a guide. Omit private session details from support requests.',
      `[Topic index](${siteUrl}/llms.txt) · [Documentation home](${siteUrl}/docs)`,
      text,
    ].join('\n\n'),
    { headers: { 'Content-Type': 'text/plain; charset=utf-8' } },
  );
}
