import { readFile } from 'node:fs/promises';
import { resolve } from 'node:path';

export const dynamic = 'force-static';

export async function GET() {
  const svg = await readFile(resolve(process.cwd(), '../site/public/favicon.svg'), 'utf8');
  return new Response(svg, { headers: { 'Content-Type': 'image/svg+xml' } });
}
