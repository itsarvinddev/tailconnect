import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { test } from 'node:test';

const base = 'https://tailconnect.com';
const source = new URL('../apps/docs/content/docs/', import.meta.url);
const site = new URL('../apps/site/dist/', import.meta.url);
function file(path) {
  return readFileSync(new URL(path.slice(1), site), 'utf8');
}
function metadata(folder = '') {
  return JSON.parse(readFileSync(new URL(`${folder}meta.json`, source), 'utf8'));
}
const sections = metadata().pages.filter((p) => p !== 'index');
const pages = [
  '/docs',
  ...sections.flatMap((s) => metadata(`${s}/`).pages.map((name) => `/docs/${s}/${name}`)),
];
const sitePages = ['/stats'];
const logicalFile = (path) =>
  pages.includes(path) || sitePages.includes(path)
    ? `${path}.html`
    : path === '/'
      ? '/index.html'
      : path;
const markdown = (path) => `/llms.mdx${path}.md`;
function checkLink(href, from) {
  const link = new URL(href, base + from);
  if (link.origin !== base) return;
  const target = logicalFile(decodeURIComponent(link.pathname));
  assert.ok(existsSync(new URL(target.slice(1), site)), `${from}: missing ${href}`);
  if (link.hash && target !== '/index.html' && target.endsWith('.html')) {
    const id = decodeURIComponent(link.hash.slice(1));
    assert.ok(file(target).includes(`id="${id}"`), `${from}: missing heading ${href}`);
  }
}
test('navigation accounts for every published source exactly once', () => {
  const files = readdirSync(source, { recursive: true })
    .filter((p) => p.endsWith('.mdx'))
    .map((p) => (p === 'index.mdx' ? '/docs' : `/docs/${p.replaceAll('\\', '/').slice(0, -4)}`));
  assert.deepEqual([...pages].sort(), files.sort());
  assert.ok(file('/index.html').includes('href="/llms.txt"'));
  assert.ok(file('/index.html').includes('<div id="root">'));
  assert.ok(!file('/index.html').includes('NEXT_REDIRECT'));
  assert.deepEqual(
    readFileSync(new URL('favicon.ico', site)),
    readFileSync(new URL('../apps/desktop/build/icons/tailconnect.ico', import.meta.url)),
  );
});
test('guide links, headings, previews, local assets, sitemap and search index resolve', () => {
  const search = JSON.parse(file('/api/search')).internalDocumentIDStore.internalIdToId;
  const sitemap = file('/sitemap.xml');
  assert.ok(file('/robots.txt').includes(`${base}/sitemap.xml`));
  for (const page of pages) {
    const html = file(logicalFile(page));
    assert.ok(html.includes(`rel="canonical" href="${base}${page}"`), page);
    assert.ok(html.includes(`type="text/markdown" href="${base}${markdown(page)}"`), page);
    assert.ok(sitemap.includes(`<loc>${base}${page}</loc>`), page);
    assert.ok(search.includes(page), page);
    const png = readFileSync(new URL(`og${page}/image.png`, site));
    assert.equal(png.toString('hex', 0, 8), '89504e470d0a1a0a');
    for (const [, href] of html.matchAll(/\s(?:href|src)="([^"]+)"/g)) checkLink(href, page);
  }
});
test('LLM index, topic bundles and complete manual contain the same Markdown and diagrams', () => {
  const index = file('/llms.txt');
  const full = file('/llms-full.txt');
  const license = 'https://creativecommons.org/licenses/by/4.0/';
  const attribution = 'Text and diagrams © TailConnect contributors';
  assert.ok(index.includes(`${attribution} · [CC BY 4.0](${license})`));
  let diagrams = 0;
  let questions = 0;
  for (const page of pages) {
    const text = file(markdown(page)).trim();
    assert.ok(text.endsWith(`${attribution} · [CC BY 4.0](${license})`), page);
    assert.match(text, /^# .+\n/);
    assert.ok(text.includes(`[Read in TailConnect Docs](${base}${page})`), page);
    assert.ok(index.includes(`(${base}${markdown(page)})`), page);
    assert.ok(full.includes(text), page);
    if (page !== '/docs') {
      const bundle = `/llms.mdx${page.slice(0, page.lastIndexOf('/'))}/llms-full.txt`;
      assert.ok(index.includes(`(${base}${bundle})`), bundle);
      assert.ok(file(bundle).includes(text), page);
    }
    if (page.startsWith('/docs/faq/')) questions += (text.match(/^### .*\? /gm) ?? []).length;
    const html = file(logicalFile(page));
    assert.ok(html.includes(attribution) && html.includes(`href="${license}" rel="license"`), page);
    if (html.includes('class="flow-figure"')) {
      diagrams++;
      assert.match(text, /1\. \*\*.+\n2\. \*\*.+\n3\. \*\*.+/);
    }
    for (const [, href] of text.matchAll(/\]\(([^)\s]+)\)/g)) {
      assert.ok(!href.startsWith('/'), `${page}: offline link ${href}`);
      checkLink(href, page);
    }
  }
  assert.ok(diagrams >= 8);
  assert.ok(questions >= 50, `Only ${questions} FAQ headings`);
  for (const [, href] of index.matchAll(/\]\((https:[^)]+)\)/g)) checkLink(href, '/llms.txt');
});
test('each page can hydrate with only its generated script hashes', () => {
  const csp = file('/.docs-csp.conf').split('\n');
  for (const page of pages) {
    const rule = csp.find((line) => line.startsWith(`${logicalFile(page)} `));
    assert.ok(rule && rule.length < 4096, page);
    assert.doesNotMatch(rule, /unsafe-inline/);
    for (const [, js] of file(logicalFile(page)).matchAll(/<script[^>]*>([\s\S]*?)<\/script>/g)) {
      if (js)
        assert.ok(
          rule.includes(`'sha256-${createHash('sha256').update(js).digest('base64')}'`),
          page,
        );
    }
  }
});
