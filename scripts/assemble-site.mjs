// Copy the static Next.js routes beside the Vite home page. Do not publish Next's
// redirect at /, build caches, arbitrary public files or anything from the checkout.
import { createHash } from 'node:crypto';
import { cp, readdir, readFile, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

const from = fileURLToPath(new URL('../apps/docs/out/', import.meta.url));
const to = fileURLToPath(new URL('../apps/site/dist/', import.meta.url));
const routes = [
  'docs',
  'docs.html',
  'docs.txt',
  '_next/static',
  'api/search',
  'og/docs',
  'llms.txt',
  'llms-full.txt',
  'llms.mdx',
  'sitemap.xml',
  'robots.txt',
];
await readFile(join(to, 'index.html'));
// Plain-text and Markdown pages have no HTML icon tag, so browsers request this fallback.
await cp(
  new URL('../apps/desktop/build/icons/tailassist.ico', import.meta.url),
  join(to, 'favicon.ico'),
);
for (const path of routes) {
  await cp(join(from, path), join(to, path), { recursive: true, force: false, errorOnExist: true });
}

// Next uses inline bootstrap scripts to hydrate its static HTML. Trust only the
// exact scripts generated for each page and keep the landing page's strict CSP.
const files = await readdir(join(to, 'docs'), { recursive: true });
const pages = [
  'docs.html',
  ...files
    .filter((f) => f.endsWith('.html'))
    .sort()
    .map((f) => `docs/${f}`),
];
const rules = [];
for (const path of pages) {
  if (!/^docs(?:\/[a-z0-9-]+)*\.html$/.test(path)) throw new Error(`Unexpected path: ${path}`);
  const html = await readFile(join(to, path), 'utf8');
  const hashes = new Set();
  for (const [, attrs, js] of html.matchAll(/<script\b([^>]*)>([\s\S]*?)<\/script>/gi)) {
    if (/\bsrc=/.test(attrs) || !js) continue;
    hashes.add(`'sha256-${createHash('sha256').update(js).digest('base64')}'`);
  }
  if (!hashes.size) throw new Error(`Missing static scripts for ${path}`);
  rules.push(`/${path} "${[...hashes].join(' ')}";`);
}
await writeFile(join(to, '.docs-csp.conf'), `${rules.join('\n')}\n`);
console.log(
  `Assembled ${pages.length} documentation pages and LLM files alongside the product website.`,
);
