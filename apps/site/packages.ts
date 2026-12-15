import { createHash } from 'node:crypto';
import { createReadStream } from 'node:fs';
import { copyFile, lstat, mkdir, readdir, readFile } from 'node:fs/promises';
import { join, resolve } from 'node:path';
import type { Plugin } from 'vite';
import { verifyChecksums } from './releaseSignature';
import { archives, filename, platforms } from './src/downloads';

const versionPattern = /^v?\d+\.\d+\.\d+(?:-[\w.-]+)?$/;
const suffixes = [
  ...platforms.flatMap((platform) => platform.files.map(([id]) => id)),
  ...archives.map(([id]) => id),
];
const checksumFile = 'SHA256SUMS.txt';
const signatureFile = 'SHA256SUMS.txt.asc';
const publicKeyFile = 'tailconnect-release.asc';

async function releaseMetadata(dir: string, name: string) {
  const path = join(dir, name);
  const stat = await lstat(path).catch((error: NodeJS.ErrnoException) => {
    if (error.code !== 'ENOENT') throw error;
    return null;
  });
  if (!stat) return null;
  if (!stat.isFile() || stat.size > 64 * 1024) throw new Error(`Invalid release file: ${name}`);
  return readFile(path, 'utf8');
}

async function verifyPackage(path: string, name: string, expected: string | undefined) {
  if (!(await lstat(path)).isFile()) throw new Error(`Invalid package: ${name}`);
  const hash = createHash('sha256');
  for await (const chunk of createReadStream(path)) hash.update(chunk);
  if (hash.digest('hex') !== expected) throw new Error(`Missing or incorrect checksum for ${name}`);
}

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
    const checksums = await releaseMetadata(dir, checksumFile);
    if (!requested && !checksums) continue;
    if (!checksums) throw new Error('Missing package checksums');
    const lines = checksums.replace(/\r?\n$/, '').split(/\r?\n/);
    const hashes = new Map<string, string>();
    for (const line of lines) {
      const match = /^([a-f0-9]{64}) [ *]([\w.-]+)$/.exec(line);
      if (match && names.includes(match[2])) hashes.set(match[2], match[1]);
    }
    if (!requested && names.some((name) => !hashes.has(name))) continue;
    if (!(await lstat(dir)).isDirectory()) throw new Error('Invalid release folder');
    const signature = await releaseMetadata(dir, signatureFile);
    const metadata = new Map<string, string>();
    if (signature !== null) {
      // A signed file cannot be filtered or reordered. Reject unexpected lines
      // and duplicate names before publishing any of its contents.
      if (hashes.size !== names.length || lines.length !== names.length)
        throw new Error('Signed checksums must list exactly the website packages');
      const publicKey = await readFile(
        new URL('../../internal/releasesign/tailconnect-release.asc', import.meta.url),
        'utf8',
      );
      await verifyChecksums(checksums, signature, publicKey);
      metadata.set(checksumFile, checksums);
      metadata.set(signatureFile, signature);
      metadata.set(publicKeyFile, publicKey);
    } else if (development) {
      metadata.set(checksumFile, names.map((name) => `${hashes.get(name)}  ${name}\n`).join(''));
    } else {
      throw new Error('Production downloads require a checksum signature (SHA256SUMS.txt.asc)');
    }
    const files = new Map<string, string>();
    for (const name of names) {
      const path = join(dir, name);
      await verifyPackage(path, name, hashes.get(name));
      files.set(name, path);
    }
    return { version, files, metadata, hashes };
  }
  return null;
}

export function downloadsPlugin(release: Awaited<ReturnType<typeof packagesForSite>>): Plugin {
  return {
    name: 'tailassist-downloads',
    config: () => ({
      define: {
        'import.meta.env.TAILASSIST_DOWNLOAD_VERSION': JSON.stringify(release?.version || ''),
        'import.meta.env.TAILASSIST_SIGNED_CHECKSUMS': JSON.stringify(
          Boolean(release?.metadata.has(signatureFile)),
        ),
      },
    }),
    configureServer(server) {
      if (!release) return;
      server.middlewares.use('/downloads/', (req, res) => {
        const name = req.url?.split('?')[0].slice(1) ?? '';
        const file = release.files.get(name);
        if (
          (!file && !release.metadata.has(name)) ||
          (req.method !== 'HEAD' && req.method !== 'GET')
        ) {
          res.writeHead(404).end();
          return;
        }
        res.setHeader('Content-Disposition', `attachment; filename="${name}"`);
        res.setHeader('Content-Type', file ? 'application/octet-stream' : 'text/plain');
        if (req.method === 'HEAD') return res.end();
        if (!file) return res.end(release.metadata.get(name));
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
      for (const [name, path] of release.files) {
        const output = join(dir, name);
        await copyFile(path, output);
        // The build may still be running when another process replaces a package.
        await verifyPackage(output, name, release.hashes.get(name));
      }
    },
    generateBundle() {
      if (!release) return;
      for (const [name, source] of release.metadata)
        this.emitFile({
          type: 'asset',
          fileName: `downloads/${name}`,
          source,
        });
    },
  };
}
