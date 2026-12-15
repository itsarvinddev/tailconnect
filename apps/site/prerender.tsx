// Generate the content from the same components used by the interactive page.
import { existsSync } from 'node:fs';
import { readFile, writeFile } from 'node:fs/promises';
import { renderToString } from 'react-dom/server';
import { loadEnv } from 'vite';
import { App } from './src/App';

const path = 'dist/index.html';
const html = await readFile(path, 'utf8');
const mount = '<div id="root"></div>';
if (!html.includes(mount)) throw new Error('Missing website root in the built HTML.');
const { VITE_TAILASSIST_URL, VITE_TAILASSIST_SOURCE_URL } = loadEnv('production', process.cwd());
if (VITE_TAILASSIST_URL && new URL(VITE_TAILASSIST_URL).protocol !== 'https:') {
  throw new Error('VITE_TAILASSIST_URL must be an HTTPS download or signup URL.');
}
const { TAILASSIST_DOWNLOAD_VERSION } = loadEnv('production', process.cwd(), 'TAILASSIST_');
const markup = renderToString(
  <App
    releaseUrl={VITE_TAILASSIST_URL}
    downloadVersion={TAILASSIST_DOWNLOAD_VERSION}
    signedChecksums={existsSync('dist/downloads/SHA256SUMS.txt.asc')}
    sourceUrl={VITE_TAILASSIST_SOURCE_URL}
  />,
);
await writeFile(
  path,
  html.replace(mount, () => `<div id="root">${markup}</div>`),
);
