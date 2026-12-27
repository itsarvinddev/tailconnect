import { loadEnv } from 'vite';

const prefixes = ['TAILCONNECT_', 'TAILASSIST_', 'VITE_TAILCONNECT_', 'VITE_TAILASSIST_'];

export function siteEnv(mode: string) {
  const all = loadEnv(mode, process.cwd(), prefixes);
  const read = (name: string, prefix = '') =>
    all[`${prefix}TAILCONNECT_${name}`] ?? all[`${prefix}TAILASSIST_${name}`];
  return {
    downloadVersion: read('DOWNLOAD_VERSION') ?? '',
    signedChecksums: read('SIGNED_CHECKSUMS') === 'true',
    releaseUrl: read('URL', 'VITE_'),
    sourceUrl: read('SOURCE_URL', 'VITE_'),
  };
}
