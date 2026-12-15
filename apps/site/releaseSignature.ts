import { execFileSync } from 'node:child_process';
import { mkdtemp, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

// gpgv trusts every key in its keyring. Build it only from the public key
// pinned in the source tree, isolated from the builder's personal keyring.
export async function verifyChecksums(checksums: string, signature: string, publicKey: string) {
  if (
    !publicKey.startsWith('-----BEGIN PGP PUBLIC KEY BLOCK-----') ||
    publicKey.includes('PRIVATE KEY')
  )
    throw new Error('Invalid public release key');
  if (
    !/^-----BEGIN PGP SIGNATURE-----\r?\n(?:Version: [^\r\n]+\r?\n)?\r?\n(?:[A-Za-z0-9+/=]+\r?\n)+-----END PGP SIGNATURE-----\r?\n?$/.test(
      signature,
    )
  )
    throw new Error('Invalid checksum signature format');

  const home = await mkdtemp(join(tmpdir(), 'tailconnect-checksums-'));
  try {
    const keyring = join(home, 'release.gpg');
    const detached = join(home, 'checksums.asc');
    await writeFile(detached, signature);
    execFileSync(
      'gpg',
      ['--no-options', '--batch', '--homedir', home, '--dearmor', '--output', keyring],
      {
        input: publicKey,
        stdio: 'pipe',
      },
    );
    const status = execFileSync(
      'gpgv',
      ['--homedir', home, '--keyring', keyring, '--status-fd', '1', detached, '-'],
      {
        input: checksums,
        stdio: 'pipe',
        encoding: 'utf8',
      },
    );
    // VALIDSIG reports the hash algorithm and signature class after the
    // public-key algorithm. Require SHA-256/384/512 and binary mode.
    const valid = status.split('\n').find((line) => line.startsWith('[GNUPG:] VALIDSIG '));
    const [hash, mode] = valid?.split(' ').slice(9, 11) ?? [];
    if (
      mode !== '00' ||
      !['8', '9', '10'].includes(hash) ||
      /\[GNUPG:\] (EXPKEYSIG|EXPSIG|REVKEYSIG) /.test(status)
    )
      throw new Error('Unexpected signature status');
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === 'ENOENT')
      throw new Error('Install gpg and gpgv to verify release checksums');
    throw new Error('Checksum signature verification failed');
  } finally {
    await rm(home, { recursive: true, force: true });
  }
}
