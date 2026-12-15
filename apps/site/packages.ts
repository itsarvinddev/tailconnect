import { createHash } from 'node:crypto';
import { createReadStream } from 'node:fs';
import { copyFile, lstat, mkdir, readdir, readFile } from 'node:fs/promises';
import { join, resolve } from 'node:path';
import type { Plugin } from 'vite';
import { archives, filename, platforms } from './src/downloads';

const versionPattern = /^v?\d+\.\d+\.\d+(?:-[\w.-]+)?$/;
const suffixes = [
  ...platforms.flatMap((platform) => platform.files.map(([id]) => id)),
  ...archives.map(([id]) => id),
];

// Serve only the release assets explicitly listed by the website. The parent
// directory also contains build logs, patches and unrelated internal tools.
export function latestVersionFirst(a: string, b: string) {
  const base = (v: string) => v.split('-')[0].replace(/^v/, '');
  const numeric = { numeric: true };
  return (
    base(b).localeCompare(base(a), 'en', numeric) ||
    Number(a.includes('-')) - Number(b.includes('-')) ||
    b.localeCompare(a, 'en', numeric)
  );
}

export async function packagesForSite(
  root: string,
  requested: string | undefined,
  development: boolean,
) {
  if (requested && !versionPattern.test(requested))
    throw new Error('Invalid TAILASSIST_DOWNLOAD_VERSION');
  const versions = requested
    ? [requested]
    : development
      ? (await readdir(root).catch(() => []))
          .filter((v) => versionPattern.test(v))
          .sort(latestVersionFirst)
      : [];
  for (const version of versions) {
    const dir = join(root, version);
    const names = suffixes.map((id) => filename(version, id));
    const checksums = await readFile(join(dir, 'SHA256SUMS.txt'), 'utf8').catch(() => '');
    const hashes = new Map(
      checksums.split(/\r?\n/).map((line) => {
        const [hash, name] = line.split(/\s+\*?/);
        return [name, hash];
      }),
    );
    if (!requested && names.some((name) => !hashes.has(name))) continue;
    if (!(await lstat(dir)).isDirectory()) throw new Error('Invalid release folder');
    const files = new Map<string, string>();
    for (const name of names) {
      const path = join(dir, name);
      if (!(await lstat(path)).isFile()) throw new Error(`Invalid package: ${name}`);
      const hash = createHash('sha256');
      for await (const chunk of createReadStream(path)) hash.update(chunk);
      if (hash.digest('hex') !== hashes.get(name))
        throw new Error(`Missing or incorrect checksum for ${name}`);
      files.set(name, path);
    }
    const manifest = names.map((name) => `${hashes.get(name)}  ${name}\n`).join('');
    return { version, files, manifest };
  }
  return null;
}

export function downloadsPlugin(release: Awaited<ReturnType<typeof packagesForSite>>): Plugin {
  return {
    name: 'tailassist-downloads',
    config: () => ({
      define: {
        'import.meta.env.TAILASSIST_DOWNLOAD_VERSION': JSON.stringify(release?.version || ''),
      },
    }),
    configureServer(server) {
      if (!release) return;
      server.middlewares.use('/downloads/', (req, res) => {
        const name = req.url?.split('?')[0].slice(1) ?? '';
        const file = release.files.get(name);
        if (
          (!file && name !== 'SHA256SUMS.txt') ||
          (req.method !== 'HEAD' && req.method !== 'GET')
        ) {
          res.writeHead(404).end();
          return;
        }
        res.setHeader('Content-Disposition', `attachment; filename="${name}"`);
        res.setHeader('Content-Type', file ? 'application/octet-stream' : 'text/plain');
        if (!file) return res.end(release.manifest);
        if (req.method === 'HEAD') return res.end();
        const stream = createReadStream(file);
        res.on('close', () => stream.destroy());
        stream.on('error', () => res.destroy());
        stream.pipe(res);
      });
    },
    async writeBundle(options) {
      if (!release || !options.dir) return;
      const dir = resolve(options.dir, 'downloads');
      await mkdir(dir, { recursive: true });
      for (const [name, path] of release.files) await copyFile(path, join(dir, name));
    },
    generateBundle() {
      if (release)
        this.emitFile({
          type: 'asset',
          fileName: 'downloads/SHA256SUMS.txt',
          source: release.manifest,
        });
    },
  };
}
