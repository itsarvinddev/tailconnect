import { readFile, writeFile } from 'node:fs/promises';
import { renderToString } from 'react-dom/server';
import { siteEnv } from './buildEnv';
import { App } from './src/App';
import { StatsPage } from './src/StatsPage';

const mount = '<div id="root"></div>';
const env = siteEnv('production');
if (env.releaseUrl && new URL(env.releaseUrl).protocol !== 'https:') {
  throw new Error('VITE_TAILCONNECT_URL must be an HTTPS download or signup URL.');
}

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
      releaseUrl={env.releaseUrl}
      downloadVersion={env.downloadVersion}
      signedChecksums={env.signedChecksums}
      sourceUrl={env.sourceUrl}
    />,
  ),
);
await prerender(
  'dist/stats.html',
  renderToString(<StatsPage releaseUrl={env.releaseUrl} downloadVersion={env.downloadVersion} />),
);
