// Keep the complete client outside Vite's SPA output. Nothing under this
// directory is served by the normal dashboard, remote proxy or guest server.
import { mkdir, readFile, writeFile } from 'node:fs/promises';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const here = dirname(fileURLToPath(import.meta.url));
const output = resolve(here, '../../../internal/macunlock/dist');
const release = resolve(dirname(fileURLToPath(import.meta.resolve('@novnc/novnc'))), '..');
const upstream = (name) => readFile(resolve(release, name), 'utf8');

const files = [
  'LICENSE.txt',
  'AUTHORS',
  'docs/LICENSE.MPL-2.0',
  'docs/LICENSE.BSD-2-Clause',
  'docs/LICENSE.BSD-3-Clause',
  'vendor/pako/LICENSE',
];
const notices = [
  'The embedded Mac screen client includes noVNC 1.7.0.',
  'Source for the unmodified JS modules and the original HTML dialog is available at',
  'https://github.com/novnc/noVNC/tree/v1.7.0',
  ...(await Promise.all(files.map(upstream))),
].join('\n');

// Reuse the upstream account dialog with its upstream event handlers. Omit
// the general-purpose connection picker, settings, clipboard and power UI.
const source = await upstream('vnc.html');
const panel = source.match(/<div id="noVNC_credentials_dlg"[\s\S]*?<\/form><\/div>/)?.[0];
if (!panel?.includes('noVNC_credentials_button')) {
  throw new Error('Review the noVNC account dialog before upgrading');
}
const html = (await readFile(resolve(here, 'frame.html'), 'utf8')).replace(
  '<!-- noVNC panel -->',
  panel
    .replace('<form>', '<form autocomplete="off" spellcheck="false" autocapitalize="none">')
    .replace('Credentials', 'Sign in to your Mac')
    .replace('Username:', 'Mac account name')
    .replace('Password:', 'Password')
    .replace('Send credentials', 'Sign in'),
);

const result = await Bun.build({
  entrypoints: [resolve(here, 'viewer.js')],
  target: 'browser',
  minify: true,
  plugins: [
    {
      name: 'novnc-release',
      setup(build) {
        build.onResolve({ filter: /^novnc-release\// }, ({ path }) => ({
          path: resolve(release, path.slice('novnc-release/'.length)),
        }));
      },
    },
  ],
});
if (!result.success || result.outputs.length !== 1) throw new AggregateError(result.logs);
await mkdir(output, { recursive: true });
await Promise.all([
  writeFile(resolve(output, 'index.html'), html),
  writeFile(resolve(output, 'viewer.js'), await result.outputs[0].text()),
  writeFile(resolve(output, 'noVNC-NOTICE.txt'), notices),
]);
