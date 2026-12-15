import { expect, test } from 'bun:test';
import { execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { latestVersionFirst, packagesForSite } from './packages';
import { verifyChecksums } from './releaseSignature';
import { archives, filename, platforms } from './src/downloads';

test('builds include only the requested complete, verified package set', async () => {
  const root = await mkdtemp(join(tmpdir(), 'tailassist-pkgs-'));
  try {
    const version = '0.2.10';
    const folder = join(root, version);
    await mkdir(folder);
    await mkdir(join(root, '0.2.11'));
    const files = [
      ...platforms.flatMap((p) => p.files.map(([suffix]) => filename(version, suffix))),
      ...archives.map(([suffix]) => filename(version, suffix)),
    ];
    const checks = [];
    for (const name of [...files, 'private.patch']) {
      await writeFile(join(folder, name), name);
      checks.push(`${createHash('sha256').update(name).digest('hex')}  ${name}`);
    }
    await writeFile(join(folder, 'SHA256SUMS.txt'), checks.join('\n'));
    expect(await packagesForSite(root, undefined, false)).toBeNull();
    const release = await packagesForSite(root, undefined, true);
    expect(release?.version).toBe(version);
    expect([...(release?.files.keys() ?? [])]).toEqual(files);
    expect(release?.metadata.get('SHA256SUMS.txt')).not.toContain('private.patch');
    expect(release?.metadata.has('SHA256SUMS.txt.asc')).toBe(false);
    await expect(packagesForSite(root, version, false)).rejects.toThrow('checksum signature');
    await expect(packagesForSite(root, '../other', false)).rejects.toThrow('Invalid');
    await writeFile(join(folder, files[0]), 'corrupt');
    await expect(packagesForSite(root, version, true)).rejects.toThrow('checksum');
    await writeFile(join(folder, 'SHA256SUMS.txt.asc'), 'invalid');
    await expect(packagesForSite(root, version, false)).rejects.toThrow('exactly');
    await writeFile(join(folder, 'SHA256SUMS.txt'), checks.slice(0, -1).join('\n'));
    await expect(packagesForSite(root, version, false)).rejects.toThrow('signature format');
    await expect(packagesForSite(root, version, true)).rejects.toThrow('signature format');
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});

test('prefer stable packages over test versions of the same release', () => {
  expect(['0.2.17-test.4', '0.2.17', '0.2.8'].sort(latestVersionFirst)[0]).toBe('0.2.17');
});

test.skipIf(!Bun.which('gpg') || !Bun.which('gpgv') || !Bun.which('gpgconf'))(
  'checksum verification binds exact bytes to the pinned key only',
  async () => {
    const home = await mkdtemp(join(tmpdir(), 'tc-test-'));
    const gpg = (args: string[], input = '') =>
      execFileSync('gpg', ['--no-options', '--batch', '--homedir', home, ...args], {
        input,
        stdio: 'pipe',
        encoding: 'utf8',
      });
    try {
      gpg([
        '--pinentry-mode',
        'loopback',
        '--passphrase',
        '',
        '--quick-generate-key',
        'Ephemeral test',
        'ed25519',
        'sign',
        '1d',
      ]);
      const key = gpg(['--armor', '--export']);
      const data = 'Checksums fixture\r\n';
      const signature = gpg(['--armor', '--detach-sign'], data);
      await verifyChecksums(data, signature, key);
      await expect(verifyChecksums(data.trim(), signature, key)).rejects.toThrow(
        'verification failed',
      );
      const pinned = await readFile(
        new URL('../../internal/releasesign/tailconnect-release.asc', import.meta.url),
        'utf8',
      );
      await expect(verifyChecksums(data, signature, pinned)).rejects.toThrow('verification failed');
    } finally {
      execFileSync('gpgconf', ['--homedir', home, '--kill', 'gpg-agent']);
      await rm(home, { recursive: true, force: true });
    }
  },
);
