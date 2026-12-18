import { readFile, writeFile } from 'node:fs/promises';
import { renderToString } from 'react-dom/server';
import { loadEnv } from 'vite';
import { App } from './src/App';
import { StatsPage } from './src/StatsPage';

const mount = '<div id="root"></div>';
const { VITE_TAILASSIST_URL, VITE_TAILASSIST_SOURCE_URL } = loadEnv('production', process.cwd());
if (VITE_TAILASSIST_URL && new URL(VITE_TAILASSIST_URL).protocol !== 'https:') {
  throw new Error('VITE_TAILASSIST_URL must be an HTTPS download or signup URL.');
}
const { TAILASSIST_DOWNLOAD_VERSION, TAILASSIST_SIGNED_CHECKSUMS } = loadEnv(
  'production',
  process.cwd(),
  'TAILASSIST_',
);

async function prerender(path: string, markup: string) {
  const html = await readFile(path, 'utf8');
  if (!html.includes(mount)) throw new Error(`Missing website root in ${path}.`);
  await writeFile(
    path,
    html.replace(mount, () => `<div id="root">${markup}</div>`),
  );
}

await prerender(
  'dist/index.html',
  renderToString(
    <App
      releaseUrl={VITE_TAILASSIST_URL}
      downloadVersion={TAILASSIST_DOWNLOAD_VERSION}
      signedChecksums={TAILASSIST_SIGNED_CHECKSUMS === 'true'}
      sourceUrl={VITE_TAILASSIST_SOURCE_URL}
    />,
  ),
);
await prerender(
  'dist/stats.html',
  renderToString(
    <StatsPage releaseUrl={VITE_TAILASSIST_URL} downloadVersion={TAILASSIST_DOWNLOAD_VERSION} />,
  ),
);
