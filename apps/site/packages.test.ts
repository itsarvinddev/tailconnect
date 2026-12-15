import { expect, test } from 'bun:test';
import { createHash } from 'node:crypto';
import { mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { latestVersionFirst, packagesForSite } from './packages';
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
    expect(release?.manifest).not.toContain('private.patch');
    await expect(packagesForSite(root, '../other', false)).rejects.toThrow('Invalid');
    await writeFile(join(folder, files[0]), 'corrupt');
    await expect(packagesForSite(root, version, false)).rejects.toThrow('checksum');
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});

test('prefer stable packages over test versions of the same release', () => {
  expect(['0.2.17-test.4', '0.2.17', '0.2.8'].sort(latestVersionFirst)[0]).toBe('0.2.17');
});
